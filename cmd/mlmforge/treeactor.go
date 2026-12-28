package main

import (
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/mlmforge/mlmforge/internal/networkengine"
	"github.com/spf13/cobra"
)

// addAdminFlag adds the required --admin-id flag to cmd.
func addAdminFlag(cmd *cobra.Command, adminID *string) {
	cmd.Flags().StringVar(adminID, "admin-id", "", "Admin who asks for the change (UUID). Recorded as unverified")
	_ = cmd.MarkFlagRequired("admin-id")
}

// addReasonFlag adds the --reason flag to cmd. Its help is usage and what
// happens to whitespace.
func addReasonFlag(cmd *cobra.Command, reason *string, usage string) {
	cmd.Flags().StringVar(reason, "reason", "", usage+". Whitespace around the reason is removed. A blank value is refused")
	markFlag(cmd.Flags(), "reason", textFlag)
}

// checkReasonFlag refuses a blank reason that was given to cmd's --reason flag.
func checkReasonFlag(cmd *cobra.Command, reason string) error {
	if cmd.Flags().Changed("reason") && strings.TrimSpace(reason) == "" {
		return fmt.Errorf("--reason %q is blank", reason)
	}
	return nil
}

// adminActor returns the actor for one run of a command by adminID.
func adminActor(adminID, permission string) networkengine.Actor {
	return adminActorFor(uuid.New(), adminID, permission)
}

// adminActorFor returns the actor for request, which adminID asked for.
func adminActorFor(request uuid.UUID, adminID, permission string) networkengine.Actor {
	return networkengine.Actor{
		Type:       networkengine.ActorTypeAdmin,
		ID:         adminID,
		Verified:   false,
		Permission: permission,
		RequestID:  request.String(),
	}
}
