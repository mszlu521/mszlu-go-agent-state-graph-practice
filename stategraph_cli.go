package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: go run . <start|show|resume> [flags]")
		os.Exit(2)
	}
	command := os.Args[1]
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	db := fs.String("db", "./stategraph.sqlite", "SQLite path")
	thread := fs.String("thread", "demo-001", "thread id")
	owner := fs.String("owner", "learner-a", "viewer or owner")
	decision := fs.String("decision", "", "required for resume: approve or reject")
	version := fs.Int("version", 4, "expected version")
	_ = fs.Parse(os.Args[2:])
	store, err := OpenStateGraphStore(*db)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	defer store.Close()
	var view ThreadView
	switch command {
	case "start":
		view, err = store.Start(*thread, *owner, "课程下载故障", "下载返回 503")
	case "show":
		view, err = store.Get(*thread, *owner)
	case "resume":
		view, err = store.Resume(*thread, *owner, *decision, *version, *thread+":decision")
	default:
		fmt.Fprintln(os.Stderr, "unknown command")
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Printf("thread=%s owner=%s state=%s version=%d category=%s policy=%s events=%d\n", view.ThreadID, view.Owner, view.State, view.Version, view.Category, view.PolicyID, len(view.Events))
	for _, event := range view.Events {
		detail := strings.ReplaceAll(strings.ReplaceAll(event.Detail, "\\", "\\\\"), "\n", "\\n")
		fmt.Printf("event id=%d actor=%s type=%s from=%s to=%s version=%d detail=%s created_at_unix_ms=%d\n",
			event.ID, event.Actor, event.Type, event.FromState, event.ToState, event.Version, detail, event.CreatedAt)
	}
}
