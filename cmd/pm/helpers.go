package main

import (
	"context"
	"flag"
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func resolveAccountRef(ctx context.Context, c *container.Container, name string) (models.Account, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return models.Account{}, fmt.Errorf("-account is required")
	}
	accounts, err := c.Accounts.ListAll(ctx)
	if err != nil {
		return models.Account{}, fmt.Errorf("list accounts: %w", err)
	}
	account, ambiguous := models.MatchAccountRef(accounts, name, func(a, b string) bool { return a == b })
	if len(ambiguous) > 0 {
		return models.Account{}, fmt.Errorf("account name %q is ambiguous: matches %s", name, strings.Join(ambiguous, ", "))
	}
	if account == nil {
		return models.Account{}, fmt.Errorf("no account matches %q", name)
	}
	return *account, nil
}

// resolveGroupRef resolves ref as a group UUID first, falling back to an
// exact name match — so -group flags accept either a UUID or a group name.
func resolveGroupRef(ctx context.Context, c *container.Container, ref string) (models.Group, error) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return models.Group{}, fmt.Errorf("-group is required")
	}
	if id, err := uuidx.Parse(ref); err == nil {
		g, err := c.Groups.GetByID(ctx, id)
		if err != nil {
			return models.Group{}, fmt.Errorf("get group: %w", err)
		}
		if g != nil {
			return *g, nil
		}
	}
	groups, err := c.Groups.ListAll(ctx)
	if err != nil {
		return models.Group{}, fmt.Errorf("list groups: %w", err)
	}
	g, err := models.MatchGroupName(groups, ref)
	if err != nil {
		return models.Group{}, fmt.Errorf("%w: use a group UUID", err)
	}
	if g != nil {
		return *g, nil
	}
	return models.Group{}, fmt.Errorf("no group matches %q", ref)
}

// loadByID parses the value of an -id flag and reads that row with get, which
// returns nil for an absent row. kind names the row in errors.
func loadByID[T any](
	ctx context.Context, kind, rawID string,
	get func(context.Context, uuidx.UUID) (*T, error),
) (uuidx.UUID, *T, error) {
	id, err := uuidx.Parse(rawID)
	if err != nil {
		return uuidx.UUID{}, nil, fmt.Errorf("invalid -id: %w", err)
	}
	row, err := get(ctx, id)
	if err != nil {
		return uuidx.UUID{}, nil, fmt.Errorf("get %s: %w", kind, err)
	}
	if row == nil {
		return uuidx.UUID{}, nil, fmt.Errorf("%s %s not found", kind, rawID)
	}
	return id, row, nil
}

// loadByIDFlag is loadByID for a verb whose only flag is -id.
func loadByIDFlag[T any](
	ctx context.Context, kind, verb string, args []string,
	get func(context.Context, uuidx.UUID) (*T, error),
) (uuidx.UUID, *T, error) {
	fs := flag.NewFlagSet("pm "+kind+" "+verb, flag.ExitOnError)
	idRaw := fs.String("id", "", kind+" id (required)")
	if err := parseFlags(fs, args); err != nil {
		return uuidx.UUID{}, nil, err
	}
	return loadByID(ctx, kind, *idRaw, get)
}

// deleteByID runs a "delete -id" verb: a missing row is an error, a removed one is
// reported on stdout.
func deleteByID[T any](
	ctx context.Context, kind string, args []string,
	get func(context.Context, uuidx.UUID) (*T, error),
	remove func(context.Context, uuidx.UUID) error,
) error {
	id, _, err := loadByIDFlag(ctx, kind, "delete", args, get)
	if err != nil {
		return err
	}
	if err := remove(ctx, id); err != nil {
		return fmt.Errorf("delete %s: %w", kind, err)
	}
	return printJSON(map[string]string{"status": "deleted", "id": id.String()})
}

// The built-in integer flags infer the base, so 010 means 8 and 09 fails.
type decimalInt[T int | int64] struct {
	value T
}

func decimalIntFlag[T int | int64](fs *flag.FlagSet, name string, def T, usage string) *T {
	v := &decimalInt[T]{value: def}
	fs.Var(v, name, usage)
	return &v.value
}

func (v *decimalInt[T]) String() string { return strconv.FormatInt(int64(v.value), 10) }

func (v *decimalInt[T]) Set(raw string) error {
	n, err := strconv.ParseInt(raw, 10, reflect.TypeFor[T]().Bits())
	if err != nil {
		return fmt.Errorf("expected a base-10 integer: %w", err)
	}
	v.value = T(n)
	return nil
}

func parseDecimalFloat(name, raw string) (float64, error) {
	// ParseFloat also accepts hexadecimal floats and Go digit separators.
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || strings.ContainsAny(raw, "xX_") || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, fmt.Errorf("-%s must be a finite decimal number", name)
	}
	return value, nil
}
