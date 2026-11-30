package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/turnip-sh/turnip/internal/config"
)

// OperationTTL is a leak-prevention safety net, not a correctness
// mechanism: an Operation Record is deleted explicitly once finalized
// (result.go, sweep.go); this only guards against a Server crash between
// finalizing and deleting. It is an hour past abandonAfter, so the sweep
// always finds a started record to abandon before Redis removes it.
const OperationTTL = 25 * time.Hour

// abandonAfter is how long after dispatch the sweep gives up on an
// Operation that started but never reported a result.
const abandonAfter = 24 * time.Hour

// OperationRecord is the per-Operation context persisted in Redis so any
// Server replica's gRPC handler or sweep tick can act on an Operation ID
// it did not itself create the Job for.
type OperationRecord struct {
	OperationID string         `json:"operation_id"`
	ProjectKey  string         `json:"project_key"`
	Project     config.Project `json:"project"`
	Owner       string         `json:"owner"`
	Repo        string         `json:"repo"`
	// RepositoryID is the repository's numeric GitHub id, from the
	// webhook. It names the repository's Secret
	// (jobs.RepositorySecretName), so the sweep's start-timeout hint names
	// the same Secret the Pod mounts from.
	RepositoryID   int64 `json:"repository_id"`
	InstallationID int64 `json:"installation_id"`
	PRNumber       int   `json:"pr_number"`
	// HeadSHA is the pull request's head when the command was given. Only
	// the results comment's trailer reads it: the Operation runs at
	// Commit, with BaseCommit merged in (none when there was no base
	// branch). A plan's Commit is the head; a mutating Operation's is its
	// plan's, and so is its BaseCommit. The Job, the check and the Outcome
	// all read Commit.
	HeadSHA    string   `json:"head_sha"`
	Commit     string   `json:"commit"`
	BaseCommit string   `json:"base_commit,omitempty"`
	Operation  string   `json:"operation"`
	ExtraArgs  []string `json:"extra_args,omitempty"`
	// TokenRepositories is the repository scope this Operation's clone
	// credential is minted for, resolved at dispatch — when the Project,
	// the commit and the submodule mode are all in hand — and consumed
	// when the Runner fetches. Empty means the installation's full
	// breadth, which a recursive submodule clone requires (Slice 24,
	// Requirement 1.4). Not a secret: it is a list of repository names.
	TokenRepositories []string `json:"token_repositories,omitempty"`
	TriggeredBy       string   `json:"triggered_by"`
	// TriggerID names the trigger record this Operation belongs to, and
	// CommandIndex the command within it. Empty and zero for an Operation
	// with no trigger record, which finalizes without adding a result.
	TriggerID    string `json:"trigger_id,omitempty"`
	CommandIndex int    `json:"command_index,omitempty"`
	CheckRunID   int64  `json:"check_run_id,omitempty"`
	// CheckRunError is why the Project_Check could not be created, when it
	// could not. The Operation runs anyway, and its result says so with
	// this text when it is finalized, on whichever replica that is.
	CheckRunError string    `json:"check_run_error,omitempty"`
	JobName       string    `json:"job_name,omitempty"`
	StartDeadline int64     `json:"start_deadline"`
	Started       bool      `json:"started"`
	Finalized     bool      `json:"finalized"`
	CreatedAt     time.Time `json:"created_at"`
}

func OperationKey(operationID string) string {
	return "operation:" + operationID
}

// recordStore persists OperationRecords in Redis. Mirrors
// internal/lock/redis.go's pattern: GET, cjson.decode, check, mutate, SET
// ... KEEPTTL, all inside one Lua script so Redis's single-threaded
// script execution provides atomicity without WATCH/MULTI.
type recordStore struct {
	client *redis.Client
}

func newRecordStore(client *redis.Client) *recordStore {
	return &recordStore{client: client}
}

// SetJobName records the created Job's name. The record is readable from
// the moment admission wrote it, so a Runner starting or the sweep may
// write or delete it meanwhile; mutate compares and sets, and never brings
// a deleted record back.
func (s *recordStore) SetJobName(ctx context.Context, operationID, jobName string) error {
	return s.mutate(ctx, operationID, func(rec *OperationRecord) { rec.JobName = jobName })
}

// SetCheckRun records the check run created after admission: its ID, or
// why it could not be created. Written through mutate, as SetJobName is.
func (s *recordStore) SetCheckRun(ctx context.Context, operationID string, checkRunID int64, checkRunError string) error {
	return s.mutate(ctx, operationID, func(rec *OperationRecord) {
		rec.CheckRunID = checkRunID
		rec.CheckRunError = checkRunError
	})
}

func (s *recordStore) mutate(ctx context.Context, operationID string, fn func(*OperationRecord)) error {
	key := OperationKey(operationID)
	for range recordMutateAttempts {
		raw, err := s.client.Get(ctx, key).Result()
		if errors.Is(err, redis.Nil) {
			return fmt.Errorf("orchestrator: operation record %q not found", operationID)
		}
		if err != nil {
			return fmt.Errorf("orchestrator: reading operation record %q: %w", operationID, err)
		}
		var rec OperationRecord
		if err := json.Unmarshal([]byte(raw), &rec); err != nil {
			return fmt.Errorf("orchestrator: decoding operation record %q: %w", operationID, err)
		}
		fn(&rec)
		payload, err := json.Marshal(&rec)
		if err != nil {
			return fmt.Errorf("orchestrator: marshaling operation record %q: %w", operationID, err)
		}
		res, err := s.client.Eval(ctx, mutateRecordScript, []string{key}, raw, payload).Int()
		if err == nil && res == 1 {
			return nil
		}
		// A lost reply's retry finds this write already made.
		if current, gerr := s.client.Get(ctx, key).Result(); gerr == nil && current == string(payload) {
			return nil
		}
		switch {
		case err != nil:
			return fmt.Errorf("orchestrator: updating operation record %q: %w", operationID, err)
		case res == -1:
			return fmt.Errorf("orchestrator: operation record %q not found", operationID)
		}
		// Another writer (the Runner starting, a claim) moved the record
		// between the read and the write: apply fn again to what it holds.
	}
	return fmt.Errorf("orchestrator: updating operation record %q: it kept changing under the update", operationID)
}

// recordMutateAttempts bounds mutate's compare-and-set loop, as the lock
// package bounds its own.
const recordMutateAttempts = 5

// mutateRecordScript writes an Operation Record only if it still holds the
// value the caller read, keeping its TTL, and never recreates one that is
// gone: a finalized Operation's record must stay deleted, since whether an
// Operation is running is read from its record's existence.
//
// KEYS[1] = operation:<id>; ARGV[1] = the value read; ARGV[2] = the new one.
// Returns 1 when written, 0 when the record changed, -1 when it is gone.
const mutateRecordScript = `
local current = redis.call('GET', KEYS[1])
if not current then
    return -1
end
if current ~= ARGV[1] then
    return 0
end
redis.call('SET', KEYS[1], ARGV[2], 'KEEPTTL')
return 1
`

func (s *recordStore) get(ctx context.Context, operationID string) (*OperationRecord, error) {
	raw, err := s.client.Get(ctx, OperationKey(operationID)).Bytes()
	if err == redis.Nil {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("orchestrator: reading operation record %q: %w", operationID, err)
	}
	var rec OperationRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, fmt.Errorf("orchestrator: decoding operation record %q: %w", operationID, err)
	}
	return &rec, nil
}

// markStartedScript atomically marks an Operation Record started, unless
// it's already finalized or already gone (Requirement 8.2). Also reports
// whether this call performed the false→true transition, and the
// record's created_at when it did — Requirement 2.3's Runner Job Start
// Latency needs both to be observed exactly once per Operation, cluster-
// wide, across however many Server instances or reconnects call this.
//
// KEYS[1] = operation:{id}
// Returns {-1, ""} if the record is gone or already finalized, {1,
// created_at} if this call performed the transition, {0, ""} if it was
// already started.
const markStartedScript = `
local existing = redis.call('GET', KEYS[1])
if not existing then
    return {-1, ''}
end
local data = cjson.decode(existing)
if data.finalized then
    return {-1, ''}
end
if not data.started then
    data.started = true
    redis.call('SET', KEYS[1], cjson.encode(data), 'KEEPTTL')
    return {1, data.created_at}
end
return {0, ''}
`

// claimForFinalizationScript atomically claims an Operation Record for
// finalization, used by a genuine result (mode "result"), the timeout
// sweep (mode "timeout"), the sweep's finalization of a started Runner
// whose Job ended (mode "stopped") and the abandonment sweep (mode
// "abandon"), so exactly one of them ever finalizes a given Operation
// (design.md's Decision 1).
//
// KEYS[1] = operation:{id}
// ARGV[1] = mode: "result" | "timeout" | "stopped" | "abandon"
// ARGV[2] = now (unix seconds; only read when mode == "timeout")
// Returns 1 if this call claimed it, 0 otherwise (gone, already
// finalized, or, in timeout mode only, started since last checked or the
// deadline hasn't passed yet, or, in stopped and abandon modes, not
// started). That the Job ended is Kubernetes state this script cannot
// see: the sweep reads it before a stopped claim. The 24-hour age of an
// abandon is checked by the caller against the record's immutable
// created_at.
const claimForFinalizationScript = `
local existing = redis.call('GET', KEYS[1])
if not existing then
    return 0
end
local data = cjson.decode(existing)
if data.finalized then
    return 0
end
if ARGV[1] == 'timeout' then
    if data.started then
        return 0
    end
    if tonumber(ARGV[2]) < data.start_deadline then
        return 0
    end
elseif ARGV[1] == 'abandon' or ARGV[1] == 'stopped' then
    if not data.started then
        return 0
    end
end
data.finalized = true
redis.call('SET', KEYS[1], cjson.encode(data), 'KEEPTTL')
return 1
`

// MarkStarted records that operationID has produced output (Requirement
// 8.2). A late call against an already-finalized or already-deleted
// record is silently accepted, not an error. justStarted is true only
// for the one caller, across every Server instance and every reconnect,
// whose call actually performed the false→true transition — everyone
// else gets false, so Requirement 2.3's Runner Job Start Latency
// histogram is observed exactly once per Operation.
func (s *recordStore) MarkStarted(ctx context.Context, operationID string) (justStarted bool, createdAt time.Time, err error) {
	res, err := s.client.Eval(ctx, markStartedScript, []string{OperationKey(operationID)}).Result()
	if err != nil {
		return false, time.Time{}, fmt.Errorf("orchestrator: marking operation %q started: %w", operationID, err)
	}
	items, ok := res.([]any)
	if !ok || len(items) != 2 {
		return false, time.Time{}, fmt.Errorf("orchestrator: marking operation %q started: unexpected script reply %v", operationID, res)
	}
	if toInt64(items[0]) != 1 {
		return false, time.Time{}, nil
	}
	raw, _ := items[1].(string)
	created, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("orchestrator: marking operation %q started: parsing created_at %q: %w", operationID, raw, err)
	}
	return true, created, nil
}

// ClaimForResult atomically claims operationID for a genuine HandleResult
// call. claimed is false when the record is already gone or already
// finalized (Requirement 7.9) — the caller must treat that as a no-op,
// not an error.
func (s *recordStore) ClaimForResult(ctx context.Context, operationID string) (rec *OperationRecord, claimed bool, err error) {
	return s.claim(ctx, operationID, "result", time.Time{})
}

// ClaimForTimeout atomically claims operationID for the timeout sweep.
// claimed is false when the record is gone, already finalized, has
// already started, or its start deadline hasn't passed yet (Requirement
// 8.3) — none of these are errors.
func (s *recordStore) ClaimForTimeout(ctx context.Context, operationID string, now time.Time) (rec *OperationRecord, claimed bool, err error) {
	return s.claim(ctx, operationID, "timeout", now)
}

// ClaimForAbandon atomically claims operationID for the sweep's
// abandonment of an Operation that started and has not reported within
// abandonAfter of its creation. claimed is false when the record is gone,
// already finalized, not started, or younger than abandonAfter.
func (s *recordStore) ClaimForAbandon(ctx context.Context, operationID string, now time.Time) (rec *OperationRecord, claimed bool, err error) {
	return s.claim(ctx, operationID, "abandon", now)
}

// ClaimForStopped claims a started, unfinalized record for the sweep
// to finalize as stopped, once it has read that the record's Job ended.
// It fails when a result, or another replica, claimed it first: the same
// compare-and-set as the result's claim, so a Runner reporting on its way
// out and the sweep seeing its Job end cannot both finalize it.
func (s *recordStore) ClaimForStopped(ctx context.Context, operationID string) (rec *OperationRecord, claimed bool, err error) {
	return s.claim(ctx, operationID, "stopped", time.Time{})
}

func (s *recordStore) claim(ctx context.Context, operationID, mode string, now time.Time) (*OperationRecord, bool, error) {
	// Read the record's content before attempting the claim. This is safe
	// even under a race: every field read here (Project, PR identity,
	// TriggeredBy, ...) is immutable once admission writes the record:
	// only started/finalized (and JobName/CheckRunID, both set once,
	// before this record is ever eligible to be claimed) ever change.
	rec, err := s.get(ctx, operationID)
	if err != nil {
		return nil, false, err
	}
	if rec == nil {
		return nil, false, nil
	}

	if mode == "abandon" && now.Sub(rec.CreatedAt) < abandonAfter {
		return nil, false, nil
	}

	res, err := s.client.Eval(ctx, claimForFinalizationScript, []string{OperationKey(operationID)}, mode, now.Unix()).Result()
	if err != nil {
		return nil, false, fmt.Errorf("orchestrator: claiming operation %q (%s): %w", operationID, mode, err)
	}
	if toInt64(res) != 1 {
		return nil, false, nil
	}
	return rec, true, nil
}

// Delete removes operationID's record, once fully finalized and every
// follow-up action has been attempted.
func (s *recordStore) Delete(ctx context.Context, operationID string) error {
	if err := s.client.Del(ctx, OperationKey(operationID)).Err(); err != nil {
		return fmt.Errorf("orchestrator: deleting operation record %q: %w", operationID, err)
	}
	return nil
}

// ScanOperationKeys returns every "operation:*" key, paginating through
// the full keyspace rather than truncating (this repo's established
// convention — internal/github.GetModifiedFiles's pagination loop).
func (s *recordStore) ScanOperationKeys(ctx context.Context) ([]string, error) {
	var keys []string
	var cursor uint64
	for {
		batch, next, err := s.client.Scan(ctx, cursor, "operation:*", 0).Result()
		if err != nil {
			return nil, fmt.Errorf("orchestrator: scanning operation records: %w", err)
		}
		keys = append(keys, batch...)
		if next == 0 {
			break
		}
		cursor = next
	}
	return keys, nil
}

func toInt64(v any) int64 {
	n, _ := v.(int64)
	return n
}
