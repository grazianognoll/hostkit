package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/emanuele/hostkit/backend/internal/mcp"
	"github.com/emanuele/hostkit/backend/internal/panelclient"
)

func run(ctx context.Context, args []string, in io.Reader, out, stderr io.Writer) int {
	flags := flag.NewFlagSet("hostkit-mcp", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	origin := flags.String("api-url", os.Getenv("HOSTKIT_API_URL"), "Panel origin")
	env := flags.String("api-key-env", "HOSTKIT_API_KEY", "Environment variable holding the API key")
	admin := flags.Bool("admin", false, "Use an administrator API key")
	file := flags.String("api-key-file", "", "0600 file holding the API key")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 {
		fmt.Fprintln(stderr, "Usage: hostkit-mcp --api-url URL [--admin] [--api-key-env NAME | --api-key-file FILE]. API keys must never be passed as arguments.")
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}
	key := os.Getenv(*env)
	if *file != "" {
		data, err := panelclient.ReadSecret(*file)
		if err != nil {
			fmt.Fprintln(stderr, err)
			return 3
		}
		key = strings.TrimSpace(string(data))
	}
	if key == "" {
		fmt.Fprintln(stderr, "An API key is required.")
		return 3
	}
	client, err := panelclient.New(*origin, key)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	startup, cancel := context.WithTimeout(ctx, 20*time.Second)
	discovery, err := client.Do(startup, http.MethodGet, "/api/v1/openapi.json", nil, "", false)
	cancel()
	if err != nil || discovery.Status != 200 {
		fmt.Fprintln(stderr, "Could not retrieve the OpenAPI contract.")
		return 1
	}
	catalog, err := mcp.ParseCatalog(discovery.Body)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 1
	}
	account := "/api/v1/account"
	if *admin {
		account = "/api/v1/admin/account"
	}
	server := mcp.Server{Catalog: catalog, Send: client.Do, Scopes: func(ctx context.Context) ([]string, error) {
		resp, err := client.Do(ctx, http.MethodGet, account, nil, "", false)
		if err != nil {
			return nil, err
		}
		info, err := panelclient.KeyDetails(resp)
		return info.Scopes, err
	}}
	if err := server.Stdio(ctx, in, out, key); err != nil {
		fmt.Fprintln(stderr, "Stdio session ended with an I/O or size limit error.")
		return 1
	}
	return 0
}

func main() { os.Exit(run(context.Background(), os.Args[1:], os.Stdin, os.Stdout, os.Stderr)) }
