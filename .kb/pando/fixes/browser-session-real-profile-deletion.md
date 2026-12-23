---
created_at: 2026-12-23T19:37:47.287800248Z
updated_at: 2026-12-23T19:37:47.287800248Z
tags:
    - pando
    - fix
    - browser
    - data-loss
---
# Browser session deleted the user's real browser profile (fixed 2026-12-23, uncommitted)

Found by [[pando/analysis/tools-harness-learning-review-2026-12-23.md]].

Bug: internal/llm/tools/browser_session.go stored the directory returned by startBrowserProcess as `sess.tempDir`. That directory is the caller-supplied user data dir: `cfg.BrowserUserDataDir` or the auto-detected real profile (internal/browser/detect.go Profiles, e.g. ~/.config/google-chrome/Default). CloseBrowserSession / CloseAllBrowserSessions run `os.RemoveAll(sess.tempDir)`, called on app shutdown (app.go) and session delete. Result: real Chrome profile wiped when the browser was not already running at launch (otherwise the lock error fell back to a temp profile).

Fix: discard the returned dir (`_`) in the non-remote start path; only startBrowserWithTempProfile (os.MkdirTemp) sets tempDir. Comment added.

Verified: `go build ./internal/llm/tools/` OK. No regression test yet (follow-up: test that a non-temp userDataDir is never removed; default to isolated profile).
