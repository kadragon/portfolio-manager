package main

import (
	"context"
	"flag"
	"fmt"
	"strings"

	"github.com/kadragon/portfolio-manager/internal/container"
	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

func runGroup(ctx context.Context, c *container.Container, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: pm group list|get|add|update|delete [flags]")
	}
	verb, rest := args[0], args[1:]
	switch verb {
	case "list":
		return groupList(ctx, c)
	case "get":
		return groupGet(ctx, c, rest)
	case "add":
		return groupAdd(ctx, c, rest)
	case "update":
		return groupUpdate(ctx, c, rest)
	case "delete":
		return groupDelete(ctx, c, rest)
	default:
		return fmt.Errorf("unknown group verb %q", verb)
	}
}

func groupGet(ctx context.Context, c *container.Container, args []string) error {
	_, group, err := loadByIDFlag(ctx, "group", "get", args, c.Groups.GetByID)
	if err != nil {
		return err
	}
	return printJSON(group)
}

func groupList(ctx context.Context, c *container.Container) error {
	groups, err := c.Groups.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("list groups: %w", err)
	}
	return printJSON(groups)
}

func groupAdd(ctx context.Context, c *container.Container, args []string) error {
	fs := flag.NewFlagSet("pm group add", flag.ExitOnError)
	name := fs.String("name", "", "group name (required)")
	targetRaw := fs.String("target", "0", "target percentage (required)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if strings.TrimSpace(*name) == "" {
		return fmt.Errorf("-name is required")
	}
	target, err := parseDecimalFloat("target", *targetRaw)
	if err != nil {
		return err
	}
	group, err := c.Groups.Create(ctx, *name, target)
	if err != nil {
		return fmt.Errorf("create group: %w", err)
	}
	return printJSON(group)
}

// groupUpdate applies only the flags the caller explicitly passed (via
// fs.Visit); the repository's Update treats nil pointers as unchanged.
func groupUpdate(ctx context.Context, c *container.Container, args []string) error {
	fs := flag.NewFlagSet("pm group update", flag.ExitOnError)
	idRaw := fs.String("id", "", "group id (required)")
	name := fs.String("name", "", "new name")
	targetRaw := fs.String("target", "0", "new target percentage")
	if err := parseFlags(fs, args); err != nil {
		return err
	}

	seen := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { seen[f.Name] = true })

	id, err := uuidx.Parse(*idRaw)
	if err != nil {
		return fmt.Errorf("invalid -id: %w", err)
	}

	var namePtr *string
	if seen["name"] {
		namePtr = name
	}
	var targetPtr *float64
	if seen["target"] {
		target, err := parseDecimalFloat("target", *targetRaw)
		if err != nil {
			return err
		}
		targetPtr = &target
	}

	updated, err := c.Groups.Update(ctx, id, namePtr, targetPtr)
	if err != nil {
		return fmt.Errorf("update group: %w", err)
	}
	return printJSON(updated)
}

func groupDelete(ctx context.Context, c *container.Container, args []string) error {
	return deleteByID(ctx, "group", args, c.Groups.GetByID, c.Groups.Delete)
}
