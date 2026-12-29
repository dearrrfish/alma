package app

import "github.com/yetone/alma/desktop-native/internal/api"

// Browser builds share App's pointer field but never run the native queue.
type decisionController struct{}

func (*App) decisionApprovalsChanged() {}

func (*App) decisionApprovalTaken(api.ApprovalRequest) bool { return false }
