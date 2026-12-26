// Package main implements truenas-mcp, an MCP server and CLI for looking after a TrueNAS.
package main

import (
	"os"

	"github.com/gookit/color"
	"github.com/katbyte/go-kt/clog"
	"github.com/katbyte/truenas-mcp/cli"
)

func main() {
	if err := cli.Make().Execute(); err != nil {
		clog.Log.Error(color.Sprintf("<red>truenas-mcp:</> %v", err))

		os.Exit(1)
	}

	os.Exit(0)
}
