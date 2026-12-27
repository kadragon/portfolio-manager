package main

import (
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/numeric"
)

func TestOrderPreview(t *testing.T) {
	if os.Getenv("PREVIEW_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("preview", flag.ExitOnError)
		os.Args = []string{"preview", "-account", "Savings", "-ticker", " aapl ", "-side", " BUY ", "-qty", "010", "-price", os.Getenv("PREVIEW_PRICE")}
		main()
		return
	}
	for _, tc := range []struct{ broker, warning, wrong string }{
		{"Toss", "REAL trading", "paper/demo"},
		{"KIS", "paper/demo", "REAL trading"},
	} {
		t.Run(tc.broker, func(t *testing.T) {
			t.Chdir(t.TempDir())
			c, err := container.New("test.db")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = c.Close() }()
			a, err := c.Accounts.Create(t.Context(), "My Savings", numeric.Zero)
			if err != nil {
				t.Fatal(err)
			}
			no := "12345678-01"
			a.KisAccountNo = &no
			if tc.broker == "Toss" {
				seq := int64(42)
				a.TossAccountSeq = &seq
			}
			if _, err = c.Accounts.Update(t.Context(), a); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(".env", []byte("KIS_ENV=demo\n"), 0600); err != nil {
				t.Fatal(err)
			}
			preview := func(t *testing.T, price, want string, invalid bool) {
				t.Helper()
				cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestOrderPreview$")
				cmd.Env = []string{"PREVIEW_PRICE=" + price, "PREVIEW_CHILD=1", "PORTFOLIO_DB_PATH=test.db"}
				if tc.broker == "Toss" {
					cmd.Env = append(cmd.Env, "KIS_ENV=demo")
				}
				out, err := cmd.CombinedOutput()
				if invalid {
					if err == nil || !strings.Contains(string(out), want) || strings.Contains(string(out), "[DRY RUN]") {
						t.Fatalf("price %q: expected %q without preview, got %v: %s", price, want, err, out)
					}
					return
				}
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				for _, want := range []string{"[DRY RUN]", "ticker=AAPL side=buy", "qty=10 ", want, a.Name, a.ID.String(), "broker=" + tc.broker, tc.warning} {
					if !strings.Contains(string(out), want) || strings.Contains(string(out), tc.wrong) {
						t.Fatalf("want %q without %q, got %s", want, tc.wrong, out)
					}
				}
			}
			preview(t, "", "type=market", false)
			t.Run("TestPreviewLimitPrice", func(t *testing.T) {
				preview(t, " 12.50 ", "type=limit @ 12.50", false)
				preview(t, "1O0", "price must be a valid number", true)
				preview(t, "   ", "price must be a valid number", true)
				preview(t, "0", "price must be positive", true)
				preview(t, "-1", "price must be positive", true)
			})
			if rows, err := c.OrderExecutions.ListRecent(t.Context(), 1); err != nil || len(rows) != 0 {
				t.Fatalf("preview history %v, %v", rows, err)
			}
		})
	}
}

func TestRejectUnparsedConfirmation(t *testing.T) {
	if os.Getenv("CONFIRMATION_CHILD") == "1" {
		flag.CommandLine = flag.NewFlagSet("order", flag.ExitOnError)
		os.Args = []string{"order", "-account", "test", "-ticker", "005930", "-side", "buy", "-qty", "1", "-yes", "false"}
		main()
		return
	}
	// No credentials, and opening the database directory as a file must fail.
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestRejectUnparsedConfirmation$")
	cmd.Dir = t.TempDir()
	cmd.Env = []string{"CONFIRMATION_CHILD=1", "PORTFOLIO_DB_PATH=."}
	out, err := cmd.CombinedOutput()
	if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.Contains(string(out), `unexpected argument "false"`) {
		t.Fatalf("expected usage error before account lookup, got %v: %s", err, out)
	}
}
