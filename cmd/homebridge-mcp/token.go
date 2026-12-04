package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"text/tabwriter"
	"time"

	"github.com/swiftj/homebridge-mcp/internal/auth"
)

const tokenUsage = `usage:
  homebridge-mcp token add [-data-dir dir] [-tokens-file file] <name> <scope>
  homebridge-mcp token list [-data-dir dir] [-tokens-file file]
  homebridge-mcp token revoke [-data-dir dir] [-tokens-file file] <name>

scopes: read, control, admin`

// tokenCommand manages the tokens file. Run it as the server's user so the
// file keeps the right owner.
func tokenCommand(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New(tokenUsage)
	}
	verb := args[0]
	fs := flag.NewFlagSet("homebridge-mcp token "+verb, flag.ContinueOnError)
	fs.SetOutput(stderr)
	env := &envDefaults{getenv: getenv}
	dataDir := fs.String("data-dir", env.str(envDataDir, defaultDataDir()), "directory for the server's state")
	tokensFile := fs.String("tokens-file", env.str(envTokensFile, ""), "tokens file (default <data-dir>/tokens.json)")
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	path := *tokensFile
	if path == "" {
		path = filepath.Join(*dataDir, tokensFileName)
	}
	rest := fs.Args()

	want := map[string]int{"add": 2, "list": 0, "revoke": 1}
	n, ok := want[verb]
	if !ok {
		return fmt.Errorf("unknown token command %q\n%s", verb, tokenUsage)
	}
	if len(rest) != n {
		return errors.New(tokenUsage)
	}

	store, err := auth.OpenStore(path)
	if err != nil {
		return err
	}
	switch verb {
	case "add":
		scope, err := auth.ParseScope(rest[1])
		if err != nil {
			return err
		}
		token, err := store.Add(rest[0], scope)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stderr, "Added token %q with scope %s to %s. It is shown only now:\n", rest[0], scope, path)
		_, err = fmt.Fprintln(stdout, token)
		return err
	case "list":
		tokens := store.List()
		if err := store.Err(); err != nil {
			return err
		}
		if len(tokens) == 0 {
			_, _ = fmt.Fprintf(stderr, "No tokens in %s.\n", path)
			return nil
		}
		w := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
		_, _ = fmt.Fprintln(w, "NAME\tSCOPE\tCREATED")
		for _, t := range tokens {
			_, _ = fmt.Fprintf(w, "%s\t%s\t%s\n", t.Name, t.Scope, t.Created.UTC().Format(time.RFC3339))
		}
		return w.Flush()
	default: // revoke
		if err := store.Revoke(rest[0]); err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stderr, "Revoked token %q. A running server stops accepting it within a second.\n", rest[0])
		return nil
	}
}
