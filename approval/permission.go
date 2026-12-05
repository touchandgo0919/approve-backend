package approval

import (
	"context"
	"fmt"

	"github.com/lib/pq"
)

func (s *Service) validateInitiationPermission(ctx context.Context, permission *InitiationPermission) error {
	if permission.Mode == "" {
		permission.Mode = "ALL"
	}
	if permission.Mode == "ALL" {
		permission.UserIDs = []int64{}
		permission.RoleCodes = []string{}
		return nil
	}
	if permission.Mode != "RESTRICTED" || len(permission.UserIDs)+len(permission.RoleCodes) == 0 || len(permission.UserIDs) > 100 || len(permission.RoleCodes) > 100 {
		return fmt.Errorf("%w: invalid initiation permission", ErrInvalid)
	}
	users := map[int64]bool{}
	for _, id := range permission.UserIDs {
		if id <= 0 || users[id] {
			return fmt.Errorf("%w: invalid or duplicate initiator", ErrInvalid)
		}
		users[id] = true
	}
	roles := map[string]bool{}
	for _, code := range permission.RoleCodes {
		if !fieldNamePattern.MatchString(code) || roles[code] {
			return fmt.Errorf("%w: invalid or duplicate role", ErrInvalid)
		}
		roles[code] = true
	}
	if permission.UserIDs == nil {
		permission.UserIDs = []int64{}
	}
	if permission.RoleCodes == nil {
		permission.RoleCodes = []string{}
	}
	var count int
	if len(permission.UserIDs) > 0 {
		if err := s.Repo.DB.QueryRowContext(ctx, `SELECT count(*) FROM approval_users WHERE id=ANY($1::bigint[]) AND is_active`, pq.Array(permission.UserIDs)).Scan(&count); err != nil {
			return err
		}
		if count != len(permission.UserIDs) {
			return fmt.Errorf("%w: initiator is not active", ErrInvalid)
		}
	}
	if len(permission.RoleCodes) > 0 {
		if err := s.Repo.DB.QueryRowContext(ctx, `SELECT count(*) FROM approval_roles WHERE code=ANY($1::text[]) AND is_active`, pq.Array(permission.RoleCodes)).Scan(&count); err != nil {
			return err
		}
		if count != len(permission.RoleCodes) {
			return fmt.Errorf("%w: initiation role is not active", ErrInvalid)
		}
	}
	return nil
}
