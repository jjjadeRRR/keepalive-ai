package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/akmatori/akmatori/internal/keepaliveworker"
)

const help = `Usage: keepalive worker connect --server URL --provider codex --token WORKER_TOKEN [options]

Run the participant's official Codex CLI in an isolated Docker container.
Create a worker token in the existing KEEPALIVE dashboard first.

Options:
  --server URL             Control-plane base URL (required)
  --container-server URL   URL reachable inside Docker (loopback maps automatically)
  --provider codex         P0 provider (default codex)
  --token TOKEN            Worker token; prefer KEEPALIVE_WORKER_TOKEN environment
  --name NAME              Participant label sent with claims (dashboard owns identity)
  --model MODEL            Official CLI model (default: official CLI default)
  --reasoning LEVEL        minimal, low, medium, high, xhigh (default medium)
  --image IMAGE            Docker image (default keepalive-codex-worker:local)
  --auth-file PATH         Own local Codex auth.json (default ~/.codex/auth.json)
  --task-timeout DURATION  Upper task limit (default 10m, maximum 1h)
  --help                   Show this help

Build: docker build -f deploy/worker.Dockerfile -t keepalive-codex-worker:local .
Authenticate locally: codex login
`

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func run(ctx context.Context, args []string, out, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") || len(args) == 2 && args[0] == "worker" && (args[1] == "--help" || args[1] == "-h") {
		fmt.Fprint(out, help)
		return 0
	}
	if len(args) < 2 || args[0] != "worker" || args[1] != "connect" {
		fmt.Fprintln(stderr, "Expected: keepalive worker connect --server URL (see --help).")
		return 2
	}
	c := keepaliveworker.DefaultConfig()
	c.Token = os.Getenv("KEEPALIVE_WORKER_TOKEN")
	flags := flag.NewFlagSet("worker connect", flag.ContinueOnError)
	// flag's default error text can echo a malformed flag containing a secret.
	flags.SetOutput(io.Discard)
	flags.StringVar(&c.Server, "server", c.Server, "")
	flags.StringVar(&c.ContainerServer, "container-server", c.ContainerServer, "")
	flags.StringVar(&c.Provider, "provider", c.Provider, "")
	flags.StringVar(&c.Token, "token", c.Token, "")
	flags.StringVar(&c.Name, "name", c.Name, "")
	flags.StringVar(&c.Model, "model", c.Model, "")
	flags.StringVar(&c.Reasoning, "reasoning", c.Reasoning, "")
	flags.StringVar(&c.Image, "image", c.Image, "")
	flags.StringVar(&c.AuthFile, "auth-file", c.AuthFile, "")
	flags.DurationVar(&c.TaskTimeout, "task-timeout", c.TaskTimeout, "")
	if err := flags.Parse(args[2:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, help)
			return 0
		}
		fmt.Fprintln(stderr, "Invalid worker flags; see keepalive worker connect --help.")
		return 2
	}
	if flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Unexpected positional arguments; see --help.")
		return 2
	}
	if err := c.Validate(); err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	runner := &keepaliveworker.DockerRunner{Config: c}
	if err := runner.Check(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	worker, err := keepaliveworker.New(c, runner, out)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if err := worker.Run(ctx); err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	fmt.Fprintln(out, "Worker stopped; monitoring continues on the server.")
	return 0
}
