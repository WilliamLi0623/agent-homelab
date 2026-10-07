package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// Only this literal schema trigger conflict is an allocator collision. Other
// constraints, database failures and cancellation retain their original errors.
func isHeldSessionVMIDConflict(err error) bool {
	var coded interface {
		error
		Code() int
	}
	return errors.As(err, &coded) && coded.Code() == 1811 && strings.Contains(coded.Error(), "schema17: a held VMID cannot be reserved")
}

// SessionVMIDNetHold is a non-secret inventory record for an unresolved
// network-enabled VMID hold. CreatedAt preserves the stored timestamp text,
// including the empty value used by schema defaults and historical rows.
type SessionVMIDNetHold struct {
	BindingID  string
	Generation string
	Seq        int
	VMID       int
	CreatedAt  string
}

// ListSessionVMIDNetHolds returns holds without an exact matching release.
// It reads only the append-only hold and release tables, so deleting or
// changing source checkpoints cannot hide an outstanding hold.
func (s *Store) ListSessionVMIDNetHolds(ctx context.Context) ([]SessionVMIDNetHold, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT h.runtime_binding_id, h.generation, h.seq, h.vmid, h.created_at
		FROM session_net_holds AS h
		WHERE NOT EXISTS (
			SELECT 1 FROM session_net_hold_releases AS r
			WHERE r.runtime_binding_id = h.runtime_binding_id
			  AND r.generation = h.generation
			  AND r.seq = h.seq
		)
		ORDER BY h.vmid, h.runtime_binding_id, h.generation, h.seq`)
	if err != nil {
		return nil, fmt.Errorf("list unresolved Session VMID network holds: %w", err)
	}
	defer rows.Close()

	holds := make([]SessionVMIDNetHold, 0)
	for rows.Next() {
		var hold SessionVMIDNetHold
		if err := rows.Scan(&hold.BindingID, &hold.Generation, &hold.Seq, &hold.VMID, &hold.CreatedAt); err != nil {
			return nil, fmt.Errorf("scan unresolved Session VMID network hold: %w", err)
		}
		holds = append(holds, hold)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read unresolved Session VMID network holds: %w", err)
	}
	return holds, nil
}

// HeldSessionVMIDs returns the sorted unique VMIDs with at least one
// unresolved network hold.
func (s *Store) HeldSessionVMIDs(ctx context.Context) ([]int, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT h.vmid
		FROM session_net_holds AS h
		WHERE NOT EXISTS (
			SELECT 1 FROM session_net_hold_releases AS r
			WHERE r.runtime_binding_id = h.runtime_binding_id
			  AND r.generation = h.generation
			  AND r.seq = h.seq
		)
		ORDER BY h.vmid`)
	if err != nil {
		return nil, fmt.Errorf("list held Session VMIDs: %w", err)
	}
	defer rows.Close()

	vmids := make([]int, 0)
	for rows.Next() {
		var vmid int
		if err := rows.Scan(&vmid); err != nil {
			return nil, fmt.Errorf("scan held Session VMID: %w", err)
		}
		vmids = append(vmids, vmid)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read held Session VMIDs: %w", err)
	}
	return vmids, nil
}
