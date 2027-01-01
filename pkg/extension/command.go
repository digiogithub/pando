package extension

import "context"

// This file declares the two user-facing command surfaces an extension can
// contribute: CLI subcommands of the `pando` binary, and slash commands typed
// inside a session.
//
// Neither contract mentions cobra. An out-of-tree module must not have to agree
// with core on a third-party dependency version just to add a subcommand, so
// the shape below is stdlib-only and core adapts it (internal/extensions).

// Flag declares one command-line flag. Value carries both the default and the
// type: bool, string, int and []string are supported, and anything else is
// rejected when the command is registered.
type Flag struct {
	// Name is the long flag name, without dashes.
	Name string
	// Shorthand is the optional one-letter form, without the dash.
	Shorthand string
	// Usage is the one-line help text.
	Usage string
	// Value is the default value and, by its dynamic type, the flag type.
	Value any
}

// Flags is the parsed flag set handed to a command at run time. Missing keys
// mean the flag was never declared; a declared flag is always present, holding
// its default when the user did not pass it.
type Flags map[string]any

// Bool reads a boolean flag.
func (f Flags) Bool(name string) bool {
	v, _ := f[name].(bool)
	return v
}

// String reads a string flag.
func (f Flags) String(name string) string {
	v, _ := f[name].(string)
	return v
}

// Int reads an integer flag. Both int and int64 are accepted so the same
// accessor works whichever numeric type the host's flag library produced.
func (f Flags) Int(name string) int {
	switch v := f[name].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return 0
}

// StringSlice reads a repeated string flag.
func (f Flags) StringSlice(name string) []string {
	v, _ := f[name].([]string)
	return v
}

// Command is one CLI subcommand of the pando binary.
//
// Commands are mounted under the `ext` subcommand, never at the top level:
// `pando ext <use>`. That is deliberate — an extension cannot shadow a core
// command, and `pando ext --help` lists exactly what the build added.
type Command struct {
	// Use is the command name, optionally followed by its argument sketch
	// ("sync [target]"). The first word must be unique among all extension
	// commands in the build.
	Use string
	// Short is the one-line description shown in the command list.
	Short string
	// Long is the full help text.
	Long string
	// Aliases are alternative names for the command.
	Aliases []string
	// Flags declares the command's flags.
	Flags []Flag
	// Run executes the command. args holds the positional arguments after the
	// command name. Returning an error makes the process exit non-zero with
	// that message.
	Run func(ctx context.Context, args []string, flags Flags) error
	// Subcommands nest below this one. Their Use names must be unique among
	// their siblings.
	Subcommands []Command
}

// CommandProvider is implemented by extensions that add CLI subcommands.
//
// Commands are collected before the manager provisions anything, because the
// CLI must be able to print help without starting Pando. An extension whose
// commands depend on provisioned state should do that work inside Run, not
// while building the Command value.
type CommandProvider interface {
	Extension
	Commands() []Command
}

// SlashCommand is one command a user can type in a session as "/name args".
type SlashCommand struct {
	// Name is typed after the slash, lowercase, no spaces. It must not collide
	// with a built-in command; registration rejects the collision rather than
	// letting an extension hijack /compact.
	Name string
	// Description is shown in the command palette and completions.
	Description string
	// AcceptsArgs tells the UI whether to expect text after the name.
	AcceptsArgs bool
}

// SlashResult is what running a slash command produced. Exactly one of Prompt
// and Output is normally set:
//
//   - Prompt is sent to the model as if the user had typed it, which is how
//     prompt-expanding commands (the /vulnhunt family, custom .md commands)
//     work.
//   - Output is shown to the user directly and starts no model turn, which is
//     how state-changing commands (/caveman, /goal-status) work.
//
// Setting both shows Output and then runs Prompt. Setting neither is a no-op,
// which is the right result for a command that only changed hidden state.
//
// Metadata travels with the model turn that Prompt starts. The host attaches
// it to that turn's context, so every provider request the turn makes (the
// first one and those after each tool call) can read it through TurnMetadata,
// typically from a ProviderRequestDecorator that turns it into a header. It is
// ignored when Prompt is empty, because no turn starts. The host does not
// interpret the keys; namespace them with the extension's id
// ("routing.example/task-type") so two extensions cannot collide.
type SlashResult struct {
	Prompt   string
	Output   string
	Metadata map[string]string
}

// turnMetadataKey is the context key of a turn's metadata.
type turnMetadataKey struct{}

// WithTurnMetadata returns ctx carrying md as the metadata of the model turn
// it runs. The host calls it when it starts the turn a slash command's Prompt
// produced. A nil or empty map, or one with only empty keys, leaves ctx
// unchanged. The map is copied, so the caller may reuse its own.
func WithTurnMetadata(ctx context.Context, md map[string]string) context.Context {
	if len(md) == 0 {
		return ctx
	}
	cp := make(map[string]string, len(md))
	for k, v := range md {
		if k == "" {
			continue
		}
		cp[k] = v
	}
	if len(cp) == 0 {
		return ctx
	}
	return context.WithValue(ctx, turnMetadataKey{}, cp)
}

// TurnMetadata returns the metadata of the turn ctx belongs to, or nil when the
// turn was not started by a slash command that set any. The result is a copy.
func TurnMetadata(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	md, _ := ctx.Value(turnMetadataKey{}).(map[string]string)
	if len(md) == 0 {
		return nil
	}
	cp := make(map[string]string, len(md))
	for k, v := range md {
		cp[k] = v
	}
	return cp
}

// commandSessionKey is the context key of the session a slash command was
// typed in.
type commandSessionKey struct{}

// WithCommandSession returns ctx naming sessionID as the session a slash
// command was typed in. The host calls it before RunSlashCommand. An empty
// sessionID leaves ctx unchanged: "no session" is said by not setting one.
func WithCommandSession(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, commandSessionKey{}, sessionID)
}

// CommandSession returns the session the slash command ctx belongs to was typed
// in, or "" when the host did not name one (a command run outside any session,
// or by a host that predates this function).
//
// A command that changes per-session state must act on this session, not on
// the one it last heard about from session events: with two conversations
// open, the last session announced is not necessarily the one the user is
// typing in.
func CommandSession(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(commandSessionKey{}).(string)
	return id
}

type toolSessionKey struct{}

// WithToolSession returns ctx naming sessionID as the session a tool call
// belongs to. The host calls it before Tool.Run. An empty sessionID leaves ctx
// unchanged.
func WithToolSession(ctx context.Context, sessionID string) context.Context {
	if sessionID == "" {
		return ctx
	}
	return context.WithValue(ctx, toolSessionKey{}, sessionID)
}

// ToolSession returns the session whose agent made the tool call ctx belongs
// to, or "" when the host did not name one. Tools and [ToolInterceptor]s that
// keep per-session state must use it: several sessions can run at once.
func ToolSession(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	id, _ := ctx.Value(toolSessionKey{}).(string)
	return id
}

// SlashCommandProvider is implemented by extensions that add slash commands.
// The same extension must both declare and execute them: core routes by name.
type SlashCommandProvider interface {
	Extension
	SlashCommands() []SlashCommand
	// RunSlashCommand executes one of the declared commands. args is the raw
	// text after the command name, untrimmed of internal spacing. Returning an
	// error surfaces it to the user; it does not abort the session.
	// CommandSession(ctx) names the session the command was typed in, when
	// there is one.
	RunSlashCommand(ctx context.Context, name, args string) (SlashResult, error)
}
