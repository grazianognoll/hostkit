//go:build integration

package api

import "testing"

func TestResellerPhase2Integration(t *testing.T) {
	TestResellerBrandingHostResolutionAndValidation(t)
	TestResellerUsageLedgerAndBilling(t)
	TestResellerAPIKeyAndMCPIsolation(t)
}
