package main

import (
	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

// addAdminFlag adds the required --admin-id flag to cmd.
func addAdminFlag(cmd *cobra.Command, adminID *string) {
	cmd.Flags().StringVar(adminID, "admin-id", "", "Admin who asks for the change (UUID). Recorded as given, and not verified")
	_ = cmd.MarkFlagRequired("admin-id")
}

// adminActor returns the actor for one run of a command by adminID.
func adminActor(adminID, permission string) networkengine.Actor {
	return networkengine.Actor{
		Type:       networkengine.ActorTypeAdmin,
		ID:         adminID,
		Verified:   false,
		Permission: permission,
		RequestID:  uuid.NewString(),
	}
}
