package prompt

import "testing"

func TestClassificationText(t *testing.T) {
	goal := GoalInitialPromptHeader + "\n\nYou are in GOAL MODE.\n\n## Your Objective\nfix the crash\n\n## How Goal Mode Works\n1. test everything"
	if got := ClassificationText(goal); got != "fix the crash" {
		t.Fatalf("goal objective = %q", got)
	}
	if got := ClassificationText(GoalContinuationPromptHeader + "2 of 3\n..."); got != "" {
		t.Fatalf("continuation must not be classified, got %q", got)
	}
	if got := ClassificationText("  explain the cache "); got != "explain the cache" {
		t.Fatalf("plain text = %q", got)
	}
	if !IsSyntheticUserText("\n"+GoalContinuationPromptHeader+"4 of 9") || IsSyntheticUserText("fix it") {
		t.Fatal("IsSyntheticUserText misclassifies")
	}
}

func TestSessionTaskTypeIsFrozenPerSession(t *testing.T) {
	t.Cleanup(func() { ForgetSessionTaskType("tt-1"); ForgetSessionTaskType("tt-2") })
	calls := 0
	classify := func(s string) string { calls++; return classifyTaskType(s) }
	if got := sessionTaskType("tt-1", "fix the bug", classify); got != "debug" {
		t.Fatalf("first = %q", got)
	}
	if got := sessionTaskType("tt-1", "explain the design", classify); got != "debug" || calls != 1 {
		t.Fatalf("task type not frozen: %q after %d classifications", got, calls)
	}
	// An empty first request does not freeze the fallback.
	if got := sessionTaskType("tt-2", "", classify); got != "general" {
		t.Fatalf("empty = %q", got)
	}
	if got := sessionTaskType("tt-2", "write tests for the parser", classify); got != "test" {
		t.Fatalf("after empty = %q", got)
	}
}
