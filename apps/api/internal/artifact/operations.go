package artifact

import "context"

// StorageHealth contains storage failures and abandoned publications, without object keys.
type StorageHealth struct {
	Failed  int64 `json:"failed"`
	Overdue int64 `json:"overdue"`
}

// Operations reports fixed-cardinality retained storage health.
func (s *Service) Operations(ctx context.Context) (StorageHealth, error) {
	row, err := s.q.ArtifactOperations(ctx)
	return StorageHealth{Failed: row.Failed, Overdue: row.Overdue}, err
}
