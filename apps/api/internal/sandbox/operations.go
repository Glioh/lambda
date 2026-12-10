package sandbox

import "context"

// SetAdmissionDisabled blocks new sandbox commands independently of agent mode.
// ReleaseRun, shutdown and sweepers remain enabled to free existing resources.
func (s *Service) SetAdmissionDisabled(disabled bool) { s.admissionDisabled.Store(disabled) }

// AllocationHealth is a fixed-cardinality view of retained allocation health.
type AllocationHealth struct {
	CleanupPending     int64 `json:"cleanupPending"`
	ProvisioningFailed int64 `json:"provisioningFailed"`
	Overdue            int64 `json:"overdue"`
}

// Operations reports retained failures without provider IDs or credentials.
func (s *Service) Operations(ctx context.Context) (AllocationHealth, error) {
	row, err := s.q.SandboxOperations(ctx)

	return AllocationHealth{
		CleanupPending:     row.CleanupPending,
		ProvisioningFailed: row.ProvisioningFailed,
		Overdue:            row.Overdue,
	}, err
}
