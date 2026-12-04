// Command homebridge-mcp is an MCP server for administering Homebridge.
//
// Usage:
//
//	homebridge-mcp [flags]                       serve MCP (stdio, or HTTP with -http)
//	homebridge-mcp token add <name> <scope>      create an HTTP token and print it once
//	homebridge-mcp token list                    list HTTP tokens
//	homebridge-mcp token revoke <name>           revoke an HTTP token
//	homebridge-mcp helper <operation> [args]     privileged operations, run through sudo
//
// Settings come from flags, each with an environment variable that the flag
// overrides; secrets come only from the environment or files. See
// docs/configuration.md.
package main

import (
	"fmt"
	"io"
	"os"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if err := dispatch(os.Args[1:], os.Getenv, os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "homebridge-mcp:", err)
		os.Exit(1)
	}
}

// dispatch runs the subcommand named by args[0], or the server.
func dispatch(args []string, getenv func(string) string, stdout, stderr io.Writer) error {
	if len(args) > 0 {
		switch args[0] {
		case "token":
			return tokenCommand(args[1:], getenv, stdout, stderr)
		case "helper":
			return helperCommand(args[1:], stdout)
		}
	}
	s, err := parseSettings(args, getenv, stderr)
	if err != nil {
		return err
	}
	if s.showVersion {
		_, err := fmt.Fprintln(stdout, version)
		return err
	}
	return serve(s, stderr)
}
