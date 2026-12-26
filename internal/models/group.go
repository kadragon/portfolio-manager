// Package models holds the domain types returned by repositories and consumed
// by services and the web layer, decoupled from the sqlc-generated row structs.
package models

import (
	"fmt"
	"time"

	"github.com/kadragon/portfolio-manager/internal/uuidx"
)

// Group is a portfolio group with a target allocation percentage.
type Group struct {
	ID               uuidx.UUID
	Name             string
	TargetPercentage float64
	CreatedAt        time.Time
	UpdatedAt        time.Time
}

// MatchGroupName returns the unique exact match, or nil for an unknown name.
func MatchGroupName(groups []Group, name string) (*Group, error) {
	var match *Group
	for i := range groups {
		if groups[i].Name != name {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("group name %q is ambiguous: multiple groups match", name)
		}
		match = &groups[i]
	}
	return match, nil
}
