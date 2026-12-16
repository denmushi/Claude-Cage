package main

import (
	"github.com/Lee-xeo/Claude-Cage/internal/agentcli"
	"io"
)

func runAgent(args []string, stdin io.Reader, stdout io.Writer) int {
	return agentcli.Main(args, stdin, stdout)
}
