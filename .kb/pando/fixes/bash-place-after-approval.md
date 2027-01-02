# A command runs where it was approved to run

The bash tool chose between the host shell and the container before asking for permission, and read the configuration again
when it ran the command. If the setting changed in between, or a reload had left the configuration unfinished (see
`config-reload-atomic.md`), a command approved for the container ran on the host.

`bash.go` now decides once, before the question, and passes that decision to `executeCommand`. If the container settings
changed while the question was open, nothing runs and the model is told to call the tool again.
The same goes for a command allowed outside the sandbox.

Tests: `bash_reload_test.go`; both fail with the previous code.
