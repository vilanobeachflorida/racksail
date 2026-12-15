package stick

import "context"

// Look does what Run does each time, once.
func (s *Service) Look(ctx context.Context) { s.turn(ctx) }
