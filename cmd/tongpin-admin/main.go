// Command tongpin-admin performs offline operations. It never listens on a
// network socket and never starts an assistant or the desktop application.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"time"

	"tongpin.local/lan/internal/server/backup"
	"tongpin.local/lan/internal/server/data"
	"tongpin.local/lan/internal/server/store"
	"tongpin.local/lan/internal/version"
)

type outcome struct {
	OK        bool               `json:"ok"`
	Action    string             `json:"action"`
	ServerID  string             `json:"serverId,omitempty"`
	Groups    []store.GroupAudit `json:"groups"`
	Summaries map[string]any     `json:"summaries,omitempty"`
	Changes   *differences       `json:"changes,omitempty"`
	Issues    []store.AdminIssue `json:"issues,omitempty"`
	Elapsed   int64              `json:"elapsedMs"`
}

func main() {
	if version.Requested() {
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	start := time.Now()
	out := execute(ctx, os.Args[1:])
	stop()
	out.Elapsed = time.Since(start).Milliseconds()
	if json.NewEncoder(os.Stdout).Encode(out) != nil || !out.OK {
		os.Exit(1)
	}
}

func (o *outcome) fail(err error) outcome {
	issue := store.AdminIssue{}
	switch {
	case errors.As(err, &issue):
	case errors.Is(err, context.Canceled):
		issue.Code = "cancelled"
	case errors.Is(err, data.ErrInUse):
		issue.Code = "in_use"
	case errors.Is(err, store.ErrConflict):
		issue.Code = "conflict"
	case errors.Is(err, store.ErrEnded):
		issue.Code = "group_ended"
	case errors.Is(err, os.ErrExist):
		issue.Code = "target_exists"
	case errors.Is(err, os.ErrNotExist):
		issue.Code = "missing"
	default:
		issue.Code = o.Action + "_failed"
	}
	o.Issues = append(o.Issues, issue)
	return *o
}

func execute(ctx context.Context, args []string) outcome {
	o := outcome{Groups: []store.GroupAudit{}}
	usage := func() outcome {
		fmt.Fprintln(os.Stderr, "tongpin-admin audit|backup|verify|restore|status|pause|resume|retry|rebuild|verify-owner|diff --source DIR [--target NEW_DIR] [--group ID] [--public-key KEY] [--baseline BACKUP]")
		return o.fail(store.AdminIssue{Code: "usage"})
	}

	if len(args) == 0 {
		return usage()
	}
	fs := flag.NewFlagSet("tongpin-admin", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	source := fs.String("source", "", "")
	target := fs.String("target", "", "")
	group := fs.String("group", "", "")
	public := fs.String("public-key", "", "")
	baseline := fs.String("baseline", "", "")
	if fs.Parse(args[1:]) != nil || *source == "" || fs.NArg() != 0 {
		return usage()
	}
	write := args[0] == "restore" || args[0] == "backup" || args[0] == "rebuild"
	one := args[0] == "pause" || args[0] == "resume" || args[0] == "retry" || args[0] == "rebuild" || args[0] == "verify-owner"
	if write != (*target != "") ||
		one != (*group != "") || one && !groupID.MatchString(*group) ||
		(args[0] == "verify-owner") != (*public != "") || (args[0] == "diff") != (*baseline != "") {
		return usage()
	}
	var audit store.AuditReport
	var err error
	switch args[0] {
	case "status", "pause", "resume", "retry", "rebuild", "verify-owner", "diff":
		o.Action = args[0]
		audit, err = o.manage(ctx, *source, *target, *group, *public, *baseline)
	case "audit":
		o.Action = "audit"
		audit, err = backup.Check(ctx, *source)
	case "backup":
		o.Action = "backup"
		audit, err = backup.Create(ctx, *source, *target)
	case "verify":
		o.Action = "verify"
		audit, err = backup.Verify(ctx, *source)
	case "restore":
		o.Action = "restore"
		audit, err = backup.Restore(ctx, *source, *target)
	default:
		return usage()
	}
	if err != nil {
		return o.fail(err)
	}
	o.OK = true
	o.ServerID, o.Groups = audit.ServerID, audit.Groups
	return o
}
