package app

import "github.com/wsdbb72/MusicOps/native/core/internal/workflow"

// Priority tiers for workflow jobs. taskrepo orders queued tasks by the
// numeric priority in task-index, so smaller values are claimed first.
const (
	// workflowPriorityUserRequest is for explicit user/Open API single-track
	// requests that should run ahead of everything else.
	workflowPriorityUserRequest = 1
	// workflowPriorityChart is for Apple Music chart subscriptions and
	// hot-chart/playlist imports.
	workflowPriorityChart = 2
	// workflowPrioritySubscriptionSync is for incremental sync of user
	// playlist subscriptions and interactive media intake.
	workflowPrioritySubscriptionSync = 5
	// workflowPriorityDefault is historical/default background work.
	workflowPriorityDefault = workflow.DefaultPriority
)
