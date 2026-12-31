package main

import (
	"database/sql"
	"errors"
	"path/filepath"
	"regexp"
	"strings"
)

func initWorkflowSchema(db *sql.DB) error {
	_, err := db.Exec(`
 CREATE TABLE IF NOT EXISTS run_routes(run_id TEXT PRIMARY KEY,machine TEXT NOT NULL,event_key TEXT NOT NULL,waiting INTEGER NOT NULL DEFAULT 0);
 CREATE TABLE IF NOT EXISTS run_queries(run_id TEXT NOT NULL,source TEXT NOT NULL,started INTEGER NOT NULL,elapsed INTEGER NOT NULL,status TEXT NOT NULL,summary TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS queries_by_run ON run_queries(run_id);
 CREATE TABLE IF NOT EXISTS trace_exports(run_id TEXT PRIMARY KEY,root_key TEXT NOT NULL,state TEXT NOT NULL DEFAULT 'pending',retry_at INTEGER NOT NULL DEFAULT 0);
 CREATE INDEX IF NOT EXISTS trace_due ON trace_exports(root_key,state,retry_at);
 CREATE TABLE IF NOT EXISTS owner_joins(id TEXT PRIMARY KEY,chat TEXT NOT NULL,inviter TEXT NOT NULL,profile TEXT NOT NULL,owner TEXT NOT NULL,received INTEGER NOT NULL,state TEXT NOT NULL,reason TEXT NOT NULL);
 CREATE INDEX IF NOT EXISTS owner_join_chat ON owner_joins(chat,received);`)
	return err
}

var workflowID = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.:-]{0,127}$")

func (c extConfig) machine() string {
	if len(c.Machines) == 1 {
		return c.Machines[0]
	}
	return ""
}
func (c extConfig) validateWorkflow() error {
	if len(c.Machines) > 1 || len(c.Machines) == 1 && (!workflowID.MatchString(c.machine()) || !c.diagnosticEnabled()) {
		return errors.New("select one diagnostic machine and a read-only evidence mode")
	}
	if c.TraceRoot != "" && (!filepath.IsAbs(c.TraceRoot) || filepath.Clean(c.TraceRoot) != c.TraceRoot || c.TraceRoot == "/") {
		return errors.New("choose an absolute private trace directory without traversal")
	}
	switch c.JoinMode {
	case "", "off", "observe", "confirm", "auto":
	default:
		return errors.New("invalid owner join mode")
	}
	if c.JoinProfile != "" && !workflowID.MatchString(c.JoinProfile) {
		return errors.New("invalid membership listener profile")
	}
	return nil
}

// Hold mu while using db. Close may run concurrently with a configuration change.
func (s *oncallStore) workflow(fn func(*sql.DB) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.db == nil {
		return errors.New("store closed")
	}
	return fn(s.db)
}

func configuredIDs(raw string) map[string]bool {
	ids := map[string]bool{}
	for _, s := range strings.FieldsFunc(raw, func(r rune) bool { return strings.ContainsRune(",， \r\n\t", r) }) {
		if workflowID.MatchString(s) {
			ids[s] = true
		}
	}
	return ids
}
