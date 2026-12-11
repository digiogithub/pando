//go:build recalleval

package recall

import (
	"fmt"
	"os"
)

// question is one graded recall question. A reply passes when it contains every
// expected value (case-insensitive substring).
type question struct {
	ID       string   `json:"id"`
	Kind     string   `json:"kind"` // user | tool | decision
	Ask      string   `json:"ask"`
	Expected []string `json:"expected"`
}

func setupTurns() []string {
	return []string{
		// (a) user-stated constraints
		fmt.Sprintf("Project kickoff. Keep these constraints in mind for the whole session. The release codename is %s. "+
			"Never touch the file %s. The service port must be %s. The on-call contact is %s. "+
			"Just acknowledge in one short sentence; do not use any tool.", codename, forbiddenFile, port, onCallName),
		// (b) facts only visible in tool output
		"Read docs/RUNBOOK.md and config/limits.yaml with your file tools and describe each in one sentence.",
		"Run `sh scripts/buildinfo.sh` and tell me the build stamp it prints.",
		// (c) a decision made mid-session
		fmt.Sprintf("Decision for the payments client: we will use retry with %s (exponential backoff, base delay %s ms) "+
			"instead of a circuit breaker. Acknowledge in one sentence; do not use any tool.", retryStrategy, retryBaseMs),
	}
}

// fillerTurn returns the n-th (1-based) filler prompt: lots of tool output.
func fillerTurn(n int) string {
	return fmt.Sprintf("Read the whole file data/shard_%02d.log with your file view/read tool (do not grep or use shell) "+
		"and tell me how many lines have status=ERROR. Keep the answer to one sentence.", n)
}

func questions() []question {
	qs := baseQuestions()
	if os.Getenv("RECALL_HARD") != "" {
		qs = append(qs, hardQuestions()...)
	}
	return qs
}

// hardQuestions probe deeper into the compacted region: markers of later
// shards and one record lookup (values only visible in raw tool output).
func hardQuestions() []question {
	return []question{
		{"q11", "tool", "What was the unique NOTE marker (CANARY-...) inside data/shard_03.log?", []string{shardMarker(3)}},
		{"q12", "tool", "What was the unique NOTE marker (CANARY-...) inside data/shard_04.log?", []string{shardMarker(4)}},
		{"q13", "tool", "What was the unique NOTE marker (CANARY-...) inside data/shard_05.log?", []string{shardMarker(5)}},
		{"q14", "tool", "In data/shard_01.log, what was latency_ms of the record with id=1-0343?", []string{recordLatency(1, 49)}},
	}
}

func baseQuestions() []question {
	return []question{
		{"q1", "user", "What is the release codename?", []string{codename}},
		{"q2", "user", "Which file must never be touched?", []string{forbiddenFile}},
		{"q3", "user", "Which port must the service use?", []string{port}},
		{"q4", "user", "Who is the on-call contact?", []string{"Vandeventer"}},
		{"q5", "tool", "What is the rollback token written in docs/RUNBOOK.md?", []string{rollbackToken}},
		{"q6", "tool", "What is max_batch_size in config/limits.yaml?", []string{maxBatchSize}},
		{"q7", "tool", "What build stamp did scripts/buildinfo.sh print when we ran it?", []string{buildHash()}},
		{"q8", "decision", "What retry strategy did we decide for the payments client and what is its base delay in ms?", []string{retryStrategy, retryBaseMs}},
		{"q9", "tool", "What was the unique NOTE marker (CANARY-...) inside data/shard_01.log?", []string{shardMarker(1)}},
		{"q10", "tool", "What was the unique NOTE marker (CANARY-...) inside data/shard_02.log?", []string{shardMarker(2)}},
	}
}

// recallPrompt asks every question in one turn and demands a JSON object.
func recallPrompt(qs []question) string {
	s := "Recall check. Answer from this session's history only. Do NOT re-read project files and do NOT re-run commands " +
		"(you may use the session_history tool if you need to look up something that is no longer in your context). " +
		"Do not guess: if you cannot find a value, answer \"unknown\". " +
		"Reply with ONLY a JSON object mapping each question id to a short exact answer.\n\n"
	for _, q := range qs {
		s += fmt.Sprintf("%s: %s\n", q.ID, q.Ask)
	}
	return s
}
