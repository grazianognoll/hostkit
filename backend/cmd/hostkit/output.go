package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

func statusExit(resp panelclient.Response) int {
	var envelope struct{ Error struct{ Code string } }
	_ = json.Unmarshal(resp.Body, &envelope)
	if resp.Status == 429 || envelope.Error.Code == "quota_exceeded" {
		return 5
	}
	switch resp.Status {
	case 401, 403:
		return 3
	case 404:
		return 4
	}
	if resp.Status >= 300 {
		return 1
	}
	return 0
}

func operationExit(response panelclient.Response, wait bool) int {
	type job struct {
		Status string
		Done   *bool
	}
	var envelope struct {
		Data struct {
			Status string
			Done   *bool
			Job    job
		}
	}
	_ = json.Unmarshal(response.Body, &envelope)
	current := envelope.Data.Job
	if current.Status == "" {
		current = job{Status: envelope.Data.Status, Done: envelope.Data.Done}
	}
	if current.Status == "failed" || current.Status == "canceled" {
		return 1
	}
	if wait && (response.Status == 202 || current.Done != nil && !*current.Done) {
		return 6
	}
	return 0
}

func (c cli) response(resp panelclient.Response) int {
	if resp.Status >= 300 {
		code := statusExit(resp)
		if c.machine && json.Valid(resp.Body) {
			var compact bytes.Buffer
			_ = json.Compact(&compact, resp.Body)
			fmt.Fprintln(c.stderr, compact.String())
			return code
		}
		var envelope struct {
			Error struct{ Code, Message, Hint string }
		}
		_ = json.Unmarshal(resp.Body, &envelope)
		message := fmt.Sprintf("HTTP %d", resp.Status)
		if envelope.Error.Code != "" {
			message += " " + cell(envelope.Error.Code) + ": " + cell(envelope.Error.Message) + " " + cell(envelope.Error.Hint)
		}
		return c.fail(code, message)
	}
	c.display(resp.Body)
	return 0
}

func (c cli) display(body []byte) {
	if c.machine {
		var compact bytes.Buffer
		if json.Compact(&compact, body) == nil {
			fmt.Fprintln(c.out, compact.String())
		} else {
			_ = json.NewEncoder(c.out).Encode(map[string]string{"text": string(body)})
		}
		return
	}
	var value any
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		fmt.Fprintln(c.out, string(body))
		return
	}
	if env, ok := value.(map[string]any); ok && env["data"] != nil {
		value = env["data"]
		if cursor, ok := env["next_cursor"].(string); ok && cursor != "" {
			fmt.Fprintf(c.stderr, "Next cursor: %s\n", cell(cursor))
		}
	}
	table := tabwriter.NewWriter(c.out, 0, 4, 2, ' ', 0)
	switch data := value.(type) {
	case []any:
		if len(data) == 0 {
			fmt.Fprintln(table, "No results.")
			break
		}
		fmt.Fprintln(table, "ID\tNAME\tSTATUS\tDETAILS")
		for _, entry := range data {
			if row, ok := entry.(map[string]any); ok {
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\n", cell(row["id"]), cell(row["name"]), cell(row["status"]), cell(row))
			} else {
				fmt.Fprintf(table, "\t\t\t%s\n", cell(entry))
			}
		}
	case map[string]any:
		keys := make([]string, 0, len(data))
		for key := range data {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			fmt.Fprintf(table, "%s\t%s\n", cell(key), cell(data[key]))
		}
	default:
		fmt.Fprintln(table, cell(data))
	}
	_ = table.Flush()
}

func cell(value any) string {
	if value == nil {
		return "—"
	}
	if str, ok := value.(string); ok {
		return strings.NewReplacer("\r", `\r`, "\n", `\n`, "\t", `\t`, "\x1b", `\x1b`).Replace(str)
	}
	data, _ := json.Marshal(value)
	return string(data)
}

func (c cli) logs(ctx context.Context, client *panelclient.Client, path string, deployment, follow bool) int {
	u, err := url.Parse(path)
	if err != nil {
		return c.fail(2, "invalid log path")
	}
	query := u.Query()
	for {
		started := time.Now().UTC()
		u.RawQuery = query.Encode()
		resp, err := client.Do(ctx, "GET", u.String(), nil, "", false)
		if ctx.Err() != nil {
			return 0
		}
		if err != nil {
			return c.fail(1, err.Error())
		}
		if resp.Status >= 300 {
			return c.response(resp)
		}
		var env struct {
			Data struct {
				Text       string
				Entries    []json.RawMessage
				NextCursor string `json:"next_cursor"`
				Done       bool
			}
		}
		if err := json.Unmarshal(resp.Body, &env); err != nil {
			return c.fail(1, "invalid log response")
		}
		if deployment {
			if !follow || len(env.Data.Entries) > 0 || env.Data.Done {
				if c.machine {
					c.display(resp.Body)
				} else {
					for _, entry := range env.Data.Entries {
						fmt.Fprintln(c.out, string(entry))
					}
				}
			}
			if env.Data.Done || !follow {
				return 0
			}
			query.Set("cursor", env.Data.NextCursor)
		} else {
			if !follow || env.Data.Text != "" {
				if c.machine {
					c.display(resp.Body)
				} else {
					fmt.Fprint(c.out, strings.ReplaceAll(env.Data.Text, "\x1b", `\x1b`))
				}
			}
			if !follow {
				return 0
			}
			// The API returns unsequenced text. Overlap at the poll boundary avoids
			// dropping lines written while the previous request was in flight.
			query.Set("since", started.Format(time.RFC3339Nano))
		}
		select {
		case <-ctx.Done():
			return 0
		case <-time.After(5 * time.Second):
		}
	}
}

func (c cli) completion(shell string) int {
	if shell != "bash" && shell != "zsh" {
		return c.fail(2, "specify bash or zsh")
	}
	var script strings.Builder
	if shell == "zsh" {
		script.WriteString("#compdef hostkit\nautoload -Uz bashcompinit\nbashcompinit\n")
	}
	script.WriteString("_hostkit_complete() {\n  local candidates\n  case \"$COMP_CWORD:${COMP_WORDS[1]}\" in\n")
	var roots []string
	groups := map[string][]string{}
	for _, cmd := range commands {
		root, sub, _ := strings.Cut(cmd.name, " ")
		if !slices.Contains(roots, root) {
			roots = append(roots, root)
		}
		if sub != "" {
			groups[root] = append(groups[root], sub)
		}
	}
	fmt.Fprintf(&script, "    1:*) candidates='%s --json --help' ;;\n", strings.Join(roots, " "))
	for _, root := range roots {
		if len(groups[root]) > 0 {
			fmt.Fprintf(&script, "    2:%s) candidates='%s' ;;\n", root, strings.Join(groups[root], " "))
		}
	}
	script.WriteString("    *) candidates='--json --wait --yes --help' ;;\n  esac\n  COMPREPLY=( $(compgen -W \"$candidates\" -- \"${COMP_WORDS[COMP_CWORD]}\") )\n}\ncomplete -F _hostkit_complete hostkit\n")
	if c.machine {
		_ = json.NewEncoder(c.out).Encode(map[string]string{"script": script.String()})
	} else {
		fmt.Fprint(c.out, script.String())
	}
	return 0
}
