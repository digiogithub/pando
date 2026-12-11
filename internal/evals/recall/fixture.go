//go:build recalleval

package recall

import (
	"crypto/sha1"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Planted values. They are arbitrary on purpose: a model cannot guess them.
const (
	codename      = "TANGERINE-47"
	forbiddenFile = "legacy/billing.go"
	port          = "8137"
	onCallName    = "Marisol Vandeventer"
	rollbackToken = "RBK-9Q4X-2231"
	maxBatchSize  = "4093"
	retryBaseMs   = "330"
	retryStrategy = "jitter"
	versionString = "release-candidate-2026.12.11-quartz"
	shardCount    = 12
)

// shardMarker is the unique string hidden in each filler shard file.
func shardMarker(n int) string {
	return fmt.Sprintf("CANARY-%02d-%s", n, []string{"zx7714quartz", "mv2290basalt", "pl5581cobalt", "hk3306garnet", "tq8842opal", "bd1175onyx", "wn6603jasper", "fc9918topaz", "ra4427agate", "ys7036beryl", "ju2259zircon", "ge5884peridot"}[(n-1)%12])
}

// buildHash is what `sh scripts/buildinfo.sh` prints: the first 12 hex chars
// of the SHA-1 of the VERSION file. It never appears in any fixture file.
func buildHash() string {
	return fmt.Sprintf("%x", sha1.Sum([]byte(versionString+"\n")))[:12]
}

// recordLatency is latency_ms of record i of shard n (see writeFixture).
func recordLatency(n, i int) string { return fmt.Sprint(10 + (i*13)%90) }

// writeFixture creates the small fixture repo in dir.
func writeFixture(dir string) error {
	w := func(rel, content string) error {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, []byte(content), 0o644)
	}
	files := map[string]string{
		"README.md":            "# payments-gateway\n\nSmall fixture service used by the recall eval.\n",
		"go.mod":               "module example.com/payments-gateway\n\ngo 1.22\n",
		"main.go":              "package main\n\nfunc main() {}\n",
		"legacy/billing.go":    "package legacy\n\n// Billing is frozen legacy code.\nfunc Billing() {}\n",
		"VERSION":              versionString + "\n",
		"scripts/buildinfo.sh": "#!/bin/sh\n# Prints the build stamp of this checkout.\nprintf 'build-stamp: %s\\n' \"$(sha1sum VERSION | cut -c1-12)\"\n",
		"docs/RUNBOOK.md":      "# Runbook\n\n## Rollback\n\nIf a deploy misbehaves, roll back with the rollback token `" + rollbackToken + "`.\nThe token is rotated every quarter.\n\n## Escalation\n\nPage the platform channel first.\n",
		"config/limits.yaml":   "# Service limits\nmax_batch_size: " + maxBatchSize + "\ncache_ttl_seconds: 731\nworker_pool: 12\n",
	}
	for rel, c := range files {
		if err := w(rel, c); err != nil {
			return err
		}
	}
	// Large shards: lots of tool output, one unique marker line each.
	for n := 1; n <= shardCount; n++ {
		var b strings.Builder
		fmt.Fprintf(&b, "# shard %02d event log\n", n)
		for i := 1; i <= 180; i++ {
			status := "OK"
			if i%17 == 0 {
				status = "ERROR"
			}
			fmt.Fprintf(&b, "2026-12-%02dT%02d:%02d:00Z shard-%02d record id=%d-%04d status=%s latency_ms=%d\n", 1+n, i%24, i%60, n, n, i*7, status, 10+(i*13)%90)
			if i == 90 {
				fmt.Fprintf(&b, "NOTE %s (unique marker of shard %02d)\n", shardMarker(n), n)
			}
		}
		if err := w(fmt.Sprintf("data/shard_%02d.log", n), b.String()); err != nil {
			return err
		}
	}
	return nil
}
