package main

import (
	"context"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/numeric"
)

func TestRunSyncRejectsAccountWithoutBrokerLink(t *testing.T) {
	ctx := context.Background()
	c := newAccountContainer(t)
	c.KisCano = "12345678"
	c.KisAcntPrdtCd = "01"

	if _, err := c.Accounts.Create(ctx, "manual pension", numeric.Zero); err != nil {
		t.Fatalf("Create: %v", err)
	}

	err := runSync(ctx, c, []string{"-account", "manual pension"})
	if err == nil || !strings.Contains(err.Error(), "is not linked to KIS or Toss") {
		t.Fatalf("runSync error = %v; want missing broker link error", err)
	}
}

func TestRejectUnparsedConfirmation(t *testing.T) {
	c := newAccountContainer(t)
	err := runSync(t.Context(), c, []string{"-account", "test", "-confirm-empty", "false"})
	if err == nil || !strings.Contains(err.Error(), `unexpected argument "false"`) {
		t.Fatalf("expected argument error before account lookup, got %v", err)
	}
	err = runSync(t.Context(), c, []string{"-account", "test", "-confirm-empty=false"})
	if err == nil || !strings.Contains(err.Error(), "no account matches") {
		t.Fatalf("expected account lookup for explicit false, got %v", err)
	}
}
