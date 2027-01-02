# Saving a setting keeps the defaults of the others

Date: 2027-01-02.

Every save encodes the whole `Config`, so a setting that the file did not have was written as an explicit `false`, `0`
or `""`, which hides its default from then on. One save into a short `.pando.toml` changed more than 90 settings at the
next start: skills, tool discovery, LSP and automatic compaction off, the AG-UI token not required, and an empty data
directory, with which Pando did not start ("data.dir is not set"). Settings added by a later version were hit too.

- `internal/config/save_defaults.go`: `omitUnsetDefaults` leaves out a value that is empty, was not in the file and is
  not empty in a copy of the loaded configuration after the same update. Turning off something that is on by default is
  still saved. The copy is private to the saves: they never walk the configuration in use, which has no lock.

- `Load` keeps that copy also before it applies the defaults, because the migration of an old decision-model section
  saves the file from there.
- With no copy to compare with, or if the comparison fails, the file is still saved, but AG-UI never loses its token.
- `internal/config/config.go`: an empty `Data.Directory` means the global one, or else the default, with a warning, so
  files already damaged start again.

Limits:

- The other values of a file already damaged stay as they are: an explicit `false` cannot be told from a chosen one.
  Remove from the file the settings that you did not choose.
- A value that is empty in the loaded configuration because another file or an overlay says so is still written to the
  file being saved.
- The saved file lists its keys in alphabetical order.
- Older than this and not fixed: in a JSON file most settings that are on by default cannot be turned off, because
  their tags omit `false`.

Tests: `internal/config/save_defaults_test.go` compares every setting before and after a save, in TOML and JSON;
`internal/config/data_directory_test.go`.
