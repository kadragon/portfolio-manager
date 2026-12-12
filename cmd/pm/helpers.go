package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/models"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func resolveAccountByName(ctx context.Context, c *container.Container, name string) (models.Account, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return models.Account{}, fmt.Errorf("-account is required")
	}
	accounts, err := c.Accounts.ListAll(ctx)
	if err != nil {
		return models.Account{}, fmt.Errorf("list accounts: %w", err)
	}
	account, ambiguous := models.MatchAccountName(accounts, name, func(a, b string) bool { return a == b })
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
	for _, g := range groups {
		if g.Name == ref {
			return g, nil
		}
	}
	return models.Group{}, fmt.Errorf("no group matches %q", ref)
}
