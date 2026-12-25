package main

import (
	"context"
	"regexp"
	"slices"

	"tongpin.local/lan/internal/server/backup"
	"tongpin.local/lan/internal/server/store"
)

var groupID = regexp.MustCompile(`^[1-9][0-9]{9}$`)

func (o *outcome) manage(ctx context.Context, source, target, group, public, baseline string) (store.AuditReport, error) {
	var before store.AuditReport
	var err error
	if o.Action == "rebuild" {
		// A new, independently verified backup is mandatory. Recheck its
		// identity and fingerprints under the writer lock before resetting.
		if _, err = backup.Create(ctx, source, target); err != nil {
			return before, err
		}
		baseline = target
	}
	if baseline != "" {
		before, err = backup.Verify(ctx, baseline)
		if err != nil {
			return store.AuditReport{}, store.AdminIssue{Code: "verify_failed"}
		}
	}
	edit := o.Action == "pause" || o.Action == "resume" || o.Action == "retry" || o.Action == "rebuild"
	return backup.Offline(ctx, source, edit, func(db *store.Store, current store.AuditReport) error {
		if group != "" {
			idx := slices.IndexFunc(current.Groups, func(g store.GroupAudit) bool { return g.ID == group })
			if idx < 0 {
				return store.AdminIssue{Code: "group_missing"}
			}
			if edit && current.Groups[idx].Ended {
				return store.ErrEnded
			}
		}
		q := store.NewScheduler(db)
		switch o.Action {
		case "diff":
			if before.ServerID != current.ServerID {
				return store.AdminIssue{Code: "server_mismatch"}
			}
			o.Changes = compareGroups(before.Groups, current.Groups)
			return nil
		case "verify-owner":
			return db.VerifyOwner(ctx, group, public)
		case "pause", "resume":
			return q.SetPaused(ctx, group, o.Action == "pause")
		case "retry":
			return q.Retry(ctx, group)
		case "rebuild":
			if before.ServerID != current.ServerID || !slices.Equal(before.Groups, current.Groups) {
				return store.AdminIssue{Code: "source_changed"}
			}
			return q.Rebuild(ctx, group)
		case "status":
			summaries := make(map[string]any, len(current.Groups))
			for _, g := range current.Groups {
				status, err := q.SummaryStatus(ctx, g.ID)
				if err != nil {
					return err
				}
				summaries[g.ID] = status
			}
			o.Summaries = summaries
			return nil
		}
		return store.ErrInvalid
	})
}

// Compare the full audited group state, not just message counts. Before and
// after cursors identify the interval to reconcile without exporting text.
type differences struct {
	Equal  bool    `json:"equal"`
	Groups []delta `json:"groups"`
}
type delta struct {
	ID     string            `json:"id"`
	Before *store.GroupAudit `json:"before,omitempty"`
	After  *store.GroupAudit `json:"after,omitempty"`
}

func compareGroups(before, after []store.GroupAudit) *differences {
	changes := &differences{Groups: []delta{}}
	// Both reports are ordered by group ID by Store.Audit.
	for len(before) > 0 || len(after) > 0 {
		switch {
		case len(after) == 0 || len(before) > 0 && before[0].ID < after[0].ID:
			changes.Groups = append(changes.Groups, delta{ID: before[0].ID, Before: &before[0]})
			before = before[1:]
		case len(before) == 0 || after[0].ID < before[0].ID:
			changes.Groups = append(changes.Groups, delta{ID: after[0].ID, After: &after[0]})
			after = after[1:]
		default:
			if before[0] != after[0] {
				changes.Groups = append(changes.Groups, delta{before[0].ID, &before[0], &after[0]})
			}
			before, after = before[1:], after[1:]
		}
	}
	changes.Equal = len(changes.Groups) == 0
	return changes
}
