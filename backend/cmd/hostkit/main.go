package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

type cli struct {
	in                   io.Reader
	out, stderr          io.Writer
	interactive, machine bool
}

func (c cli) fail(code int, message string) int {
	if c.machine {
		_ = json.NewEncoder(c.stderr).Encode(map[string]any{"error": message, "exit_code": code})
	} else {
		fmt.Fprintln(c.stderr, message)
	}
	return code
}

func (c cli) usage() {
	lines := []string{}
	for _, cmd := range commands {
		fields := cmd.fields
		if strings.Contains(cmd.path, "{2}") {
			fields = "NAME " + fields
		}
		if cmd.name == "tenants delete" {
			fields = "[ID] " + fields
		} else if strings.Contains(cmd.path, "{1}") {
			fields = "ID " + fields
		}
		options := ""
		for _, option := range strings.Fields(cmd.options) {
			if option == "f" {
				options += " [-f]"
				continue
			}
			options += " [--" + option
			if !slices.Contains(switches, option) {
				options += " VALUE"
			}
			options += "]"
		}
		if cmd.destructive {
			options += " [--yes]"
		}
		lines = append(lines, strings.TrimSpace(cmd.name+" "+fields)+options)
	}
	if c.machine {
		_ = json.NewEncoder(c.out).Encode(map[string]any{"commands": lines})
		return
	}
	fmt.Fprintln(c.out, "Usage: hostkit [--json] COMMAND")
	for _, line := range lines {
		fmt.Fprintln(c.out, "  "+line)
	}
	fmt.Fprintln(c.out, "Use stdin for cron commands, environment values, and database or mailbox passwords.")
}

func (c cli) run(ctx context.Context, args []string) int {
	c.machine = slices.Contains(args, "--json")
	if hasAPIKeyFlag(args) {
		return c.fail(2, "API keys must come from the environment or stdin")
	}
	if len(args) == 0 || slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		c.usage()
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	cmd, positional, options, err := parse(args)
	if err != nil {
		return c.fail(2, err.Error())
	}
	if cmd.name == "completion" {
		if len(positional) != 1 {
			return c.fail(2, "specify bash or zsh")
		}
		return c.completion(positional[0])
	}
	path, err := configPath()
	if err != nil {
		return c.fail(1, err.Error())
	}
	if cmd.name == "login" {
		if len(positional) != 0 {
			return c.fail(2, "login accepts no positional arguments")
		}
		return c.login(ctx, path, options)
	}
	if cmd.name == "whoami" && len(positional) != 0 {
		return c.fail(2, "whoami accepts no positional arguments")
	}
	var op operation
	if cmd.name != "whoami" {
		op, err = cmd.operation(positional, options, c.readInput)
		if err != nil {
			return c.fail(2, err.Error())
		}
	}
	if op.destructive && options["yes"] == "" {
		if !c.interactive || c.machine || options["data"] == "-" {
			return c.fail(2, "destructive command requires --yes")
		}
		fmt.Fprint(c.stderr, "Proceed with this operation? [y/N] ")
		var answer string
		if _, err := fmt.Fscanln(c.in, &answer); err != nil || !strings.EqualFold(answer, "y") {
			return c.fail(2, "operation canceled")
		}
	}
	cfg, err := loadConfig(path)
	if err != nil {
		return c.fail(3, err.Error())
	}
	client, err := panelclient.New(cfg.Origin, cfg.Key)
	if err != nil {
		return c.fail(2, err.Error())
	}
	if cmd.name == "whoami" {
		response, err := client.Do(ctx, "GET", credentialPath(options), nil, "", false)
		if err != nil {
			return c.fail(1, err.Error())
		}
		if response.Status >= 300 {
			return c.response(response)
		}
		key, err := panelclient.KeyDetails(response)
		if err != nil {
			return c.fail(1, err.Error())
		}
		data, _ := json.Marshal(key)
		c.display(data)
		return 0
	}
	if cmd.name == "logs" {
		return c.logs(ctx, client, op.path, options["deployment"] != "", options["f"] != "")
	}
	return c.execute(ctx, client, op, options["data"])
}

func hasAPIKeyFlag(args []string) bool {
	for _, arg := range args {
		name, _, _ := strings.Cut(strings.TrimLeft(arg, "-"), "=")
		if strings.HasPrefix(arg, "-") && name == "api-key" {
			return true
		}
	}
	return false
}

func (c cli) execute(ctx context.Context, client *panelclient.Client, op operation, input string) int {
	var body io.Reader
	contentType := ""
	if len(op.body) > 0 {
		body = bytes.NewReader(op.body)
		contentType = "application/json"
	}
	if input != "" {
		switch {
		case input == "-":
			data, err := readBounded(c.in)
			if err != nil {
				return c.fail(2, err.Error())
			}
			input = string(data)
		case strings.HasPrefix(input, "@"):
			data, err := readFileInput(strings.TrimPrefix(input, "@"))
			if err != nil {
				return c.fail(2, err.Error())
			}
			input = string(data)
		}
		if !json.Valid([]byte(input)) {
			return c.fail(2, "--data must contain valid JSON")
		}
		body = strings.NewReader(input)
		contentType = "application/json"
	}
	if op.archive != "" {
		f, err := os.Open(op.archive)
		if err != nil {
			return c.fail(2, "could not open deployment archive")
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil || !info.Mode().IsRegular() {
			return c.fail(2, "deployment archive must be a regular file")
		}
		body = io.NewSectionReader(f, 0, info.Size())
		contentType = "application/gzip"
	}
	response, err := client.Do(ctx, op.method, op.path, body, contentType, op.idempotent)
	if err != nil {
		return c.fail(1, err.Error())
	}
	if code := c.response(response); code != 0 {
		return code
	}
	return operationExit(response, op.wait)
}

func credentialPath(options map[string]string) string {
	if options["admin"] == "true" {
		return "/api/v1/admin/account"
	}
	return "/api/v1/account"
}

func (c cli) login(ctx context.Context, path string, options map[string]string) int {
	cfg := config{options["api-url"], os.Getenv("HOSTKIT_API_KEY")}
	if cfg.Origin == "" {
		cfg.Origin = os.Getenv("HOSTKIT_API_URL")
	}
	if options["key-stdin"] != "" {
		key, err := c.readInput(false)
		if err != nil {
			return c.fail(3, err.Error())
		}
		cfg.Key = strings.TrimSpace(key)
	}
	if cfg.Key == "" {
		return c.fail(3, "set HOSTKIT_API_KEY or provide the key on stdin with --key-stdin")
	}
	client, err := panelclient.New(cfg.Origin, cfg.Key)
	if err != nil {
		return c.fail(2, err.Error())
	}
	response, err := client.Do(ctx, http.MethodGet, credentialPath(options), nil, "", false)
	if err != nil {
		return c.fail(1, err.Error())
	}
	if response.Status >= 300 {
		return c.fail(statusExit(response), "panel rejected the credential")
	}
	if _, err := panelclient.KeyDetails(response); err != nil {
		return c.fail(1, err.Error())
	}
	if err := saveConfig(path, cfg); err != nil {
		return c.fail(1, "could not save private configuration")
	}
	if c.machine {
		fmt.Fprintln(c.out, `{"authenticated":true}`)
	} else {
		fmt.Fprintln(c.out, "Signed in. Configuration saved.")
	}
	return 0
}

func readBounded(input io.Reader) ([]byte, error) {
	const maxInput = 1 << 20
	data, err := io.ReadAll(io.LimitReader(input, maxInput+1))
	if err != nil || len(data) > maxInput {
		return nil, errors.New("could not read input within 1 MiB")
	}
	return data, nil
}

func readFileInput(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, errors.New("could not open body file")
	}
	defer f.Close()
	return readBounded(f)
}

func (c cli) readInput(allowEmpty bool) (string, error) {
	if c.interactive {
		return "", errors.New("pipe the value on stdin from a secret manager or private file")
	}
	data, err := readBounded(c.in)
	if err != nil {
		return "", err
	}
	value := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if !allowEmpty && value == "" {
		return "", errors.New("value on stdin is required")
	}
	return value, nil
}

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()
	info, err := os.Stdin.Stat()
	app := cli{in: os.Stdin, out: os.Stdout, stderr: os.Stderr, interactive: err == nil && info.Mode()&os.ModeCharDevice != 0}
	os.Exit(app.run(ctx, os.Args[1:]))
}
