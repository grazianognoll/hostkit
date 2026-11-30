//go:build hostkit_dev

package actions

// The disposable Compose agent has no host account database or SSH server.
const developmentAccounts = true
