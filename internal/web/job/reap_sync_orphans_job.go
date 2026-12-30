package job

import (
	"github.com/GFW-knocker/3x-ui/v3/internal/logger"
	"github.com/GFW-knocker/3x-ui/v3/internal/web/service"
)

// ReapSyncOrphansJob repairs legacy activation expiry drift in bounded windows, then reaps
// sync-orphaned clients.
type ReapSyncOrphansJob struct {
	clientService    service.ClientService
	activationCursor int
}

func NewReapSyncOrphansJob() *ReapSyncOrphansJob {
	return new(ReapSyncOrphansJob)
}

func (j *ReapSyncOrphansJob) Run() {
	if next, err := j.clientService.RepairClientActivationExpiries(j.activationCursor); err != nil {
		logger.Warning("repair client activation expiries failed:", err)
	} else {
		j.activationCursor = next
	}
	if reaped, err := j.clientService.ReapSyncOrphans(); err != nil {
		logger.Warning("reap sync orphans failed:", err)
	} else if reaped > 0 {
		logger.Infof("reap sync orphans: removed %d client(s)", reaped)
	}
}
