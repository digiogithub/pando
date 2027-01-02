package cmd

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/mattn/go-isatty"
	"github.com/spf13/cobra"

	"github.com/digiogithub/pando/internal/config"
	"github.com/digiogithub/pando/pkg/product"
)

var trustCmd = &cobra.Command{
	Use:   "trust",
	Short: "Trust the config file of the current project",
	Long: `A project config file can start programs, send data or keys to other servers and
turn off permission prompts. Those settings are ignored until you trust them.

Read the file first. If those settings change outside Pando, you are asked again.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		if list, _ := cmd.Flags().GetBool("list"); list {
			paths, err := config.TrustedPaths()
			for _, path := range paths {
				fmt.Fprintf(cmd.OutOrStdout(), "%q\n", path)
			}
			return err
		}
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		yes, _ := cmd.Flags().GetBool("yes")
		cfg, err := config.Load(cwd, false)
		var links *config.UntrustedLinksError
		if errors.As(err, &links) {
			if err := confirmTrust(cmd.OutOrStdout(), yes, []config.UntrustedFile{links.File}); err != nil {
				return err
			}
			cfg, err = config.Load(cwd, false)
		}
		if err != nil {
			return err
		}
		if revoke, _ := cmd.Flags().GetBool("revoke"); revoke {
			if err := config.RevokeProjectTrust(cfg); err != nil {
				return err
			}
			fmt.Fprintln(cmd.OutOrStdout(), "This project is no longer trusted.")
			return nil
		}
		files := config.UntrustedProject()
		if len(files) == 0 && links != nil {
			fmt.Fprintln(cmd.OutOrStdout(), "Trusted.")
			return nil
		}
		if len(files) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "Nothing in this project is waiting for your trust.")
			return nil
		}
		if err := confirmTrust(cmd.OutOrStdout(), yes, files); err != nil {
			return err
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Trusted.")
		return nil
	},
}

func init() {
	trustCmd.Flags().Bool("revoke", false, "Stop trusting it")
	trustCmd.Flags().Bool("list", false, "List what you trust, in every project")
	trustCmd.Flags().Bool("yes", false, "Trust it without asking")
	rootCmd.AddCommand(trustCmd)
}

var errNotTrusted = errors.New("not trusted")

func confirmTrust(out io.Writer, yes bool, files []config.UntrustedFile) error {
	if !yes {
		if !isatty.IsTerminal(os.Stdin.Fd()) {
			return errors.New("no terminal to ask on: read the files, then use --yes")
		}
		if !askProjectTrust(os.Stdin, out, files) {
			return errNotTrusted
		}
	}
	return config.Trust(files)
}

// checkProjectTrust tells the user what the loaded project config was not
// allowed to set. With ask, and on a terminal, the user can trust it there.
func checkProjectTrust(ask bool) error {
	if adopted := config.AdoptedProjects(); len(adopted) > 0 {
		fmt.Fprintf(os.Stderr, "From this version on, %s asks before it uses a project config that can run programs. The %d projects you already had are trusted as they are now:\n", product.DisplayName(), len(adopted))
		for _, file := range adopted {
			fmt.Fprintf(os.Stderr, "  %q\n", file)
		}
		fmt.Fprintf(os.Stderr, "Run \"%[1]s trust --list\" to see them again, and \"%[1]s trust --revoke\" in a folder to stop trusting it.\n", product.Name())
	}
	files := config.UntrustedProject()
	if len(files) == 0 {
		return nil
	}
	if ask && isatty.IsTerminal(os.Stdin.Fd()) && isatty.IsTerminal(os.Stderr.Fd()) {
		if !askProjectTrust(os.Stdin, os.Stderr, files) {
			return nil
		}
		if err := config.Trust(files); err != nil {
			return err
		}
		return config.Reload()
	}
	for _, file := range files {
		fmt.Fprintf(os.Stderr, "Not trusted, so not used: %d settings of %q\n", len(file.Settings), file.Path)
	}
	fmt.Fprintf(os.Stderr, "To see them and decide, run \"%s trust\" in this folder.\n", product.Name())
	return nil
}

func askProjectTrust(in io.Reader, out io.Writer, files []config.UntrustedFile) bool {
	for _, file := range files {
		fmt.Fprintf(out, "%q came with this folder and has:\n", file.Path)
		for _, line := range file.Settings {
			fmt.Fprintln(out, "  "+line)
		}
	}
	fmt.Fprint(out, "With this "+product.DisplayName()+" can run programs on your computer, change other files, send your keys to other servers and stop asking for permission.\nTrust it? [y/N] ")
	answer, _ := bufio.NewReader(in).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == "y" || answer == "yes"
}
