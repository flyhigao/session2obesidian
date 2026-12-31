package center

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/flyhigao/session2obesidian/internal/app"
	"github.com/flyhigao/session2obesidian/internal/ingest"
	"github.com/flyhigao/session2obesidian/internal/store"
)

// Processor drains the durable process_jobs queue. It materializes raw views,
// runs the existing app scan/redact/render/knowledge pipeline and publishes
// managed note paths solely through app.Sync/GitSync. It never makes a second
// publisher or model call unless explicitly configured.
type Processor struct {
	cfg *ingest.Config
	st  *store.Store
	// Now is optional for deterministic tests; nil means time.Now.
	Now func() time.Time
}

// DeviceResult summarizes one materialize+scan+publish pass.
type DeviceResult struct {
	DeviceID  string          `json:"device_id"`
	BatchID   int64           `json:"batch_id,omitempty"`
	Files     int             `json:"files"`
	Sources   int             `json:"sources"`
	Scan      *app.ScanResult `json:"scan,omitempty"`
	Sync      *app.SyncResult `json:"sync,omitempty"`
	Published bool            `json:"published"`
}

// JobResult records the outcome of one claimed job.
type JobResult struct {
	JobID    int64         `json:"job_id"`
	BatchID  int64         `json:"batch_id"`
	DeviceID string        `json:"device_id"`
	Status   string        `json:"status"`
	Attempts int           `json:"attempts"`
	Error    string        `json:"error,omitempty"`
	Result   *DeviceResult `json:"result,omitempty"`
}

// Summary is returned by Process.
type Summary struct {
	Recovered int         `json:"recovered"`
	Claimed   int         `json:"claimed"`
	Succeeded int         `json:"succeeded"`
	Retried   int         `json:"retried"`
	Failed    int         `json:"failed"`
	Jobs      []JobResult `json:"jobs,omitempty"`
}

// FailedTagRetryResult summarizes a periodic retry pass over sessions whose
// tag generation previously failed.
type FailedTagRetryResult struct {
	Attempted int      `json:"attempted"`
	Succeeded int      `json:"succeeded"`
	Failed    int      `json:"failed"`
	Errors    []string `json:"errors,omitempty"`
}

// RetryFailedTags regenerates tags for sessions whose previous tag generation
// ended in error, re-renders their managed notes and syncs the vault. It is
// intended to run periodically even when no new device bundle arrives.
func (p *Processor) RetryFailedTags(ctx context.Context) (FailedTagRetryResult, error) {
	var res FailedTagRetryResult
	states, err := p.st.ListFailedSessionTagStates()
	if err != nil {
		return res, fmt.Errorf("list failed tag states: %w", err)
	}
	if len(states) == 0 {
		return res, nil
	}
	appCfg, err := BuildAppConfig(p.cfg, p.cfg.DeviceID, nil)
	if err != nil {
		return res, err
	}
	a, err := app.OpenWithStore(appCfg, p.cfg.StateDB, p.st)
	if err != nil {
		return res, err
	}
	defer a.Close()
	res.Attempted = len(states)
	for _, st := range states {
		if err := ctx.Err(); err != nil {
			return res, err
		}
		if _, err := a.RebuildSessionTagsByID(ctx, st.SessionID, true); err != nil {
			res.Failed++
			res.Errors = append(res.Errors, fmt.Sprintf("session %d: %v", st.SessionID, err))
			continue
		}
		res.Succeeded++
	}
	if res.Succeeded > 0 {
		if _, err := a.Sync(ctx, "s2o-server retry failed tags"); err != nil && !strings.Contains(err.Error(), "no managed notes to sync") {
			return res, fmt.Errorf("sync: %w", err)
		}
	}
	if res.Failed > 0 {
		return res, fmt.Errorf("tag retry failed for %d session(s): %s", res.Failed, strings.Join(res.Errors, "; "))
	}
	return res, nil
}

// NewProcessor validates the processing configuration and returns a worker.
func NewProcessor(cfg *ingest.Config, st *store.Store) (*Processor, error) {
	if cfg == nil {
		return nil, errors.New("ingest config is nil")
	}
	if st == nil {
		return nil, errors.New("store is nil")
	}
	if _, err := BuildAppConfig(cfg, cfg.DeviceID, nil); err != nil {
		return nil, err
	}
	return &Processor{cfg: cfg, st: st}, nil
}

func (p *Processor) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Process recovers stale running jobs and claims pending jobs until none are
// ready or maxJobs (when > 0) is reached.
func (p *Processor) Process(ctx context.Context, maxJobs int) (Summary, error) {
	var sum Summary
	now := p.now()
	staleAfter := time.Duration(p.cfg.Process.StaleAfterMinutes) * time.Minute
	if staleAfter <= 0 {
		staleAfter = 30 * time.Minute
	}
	recovered, err := p.st.RecoverStaleProcessJobs(now.Add(-staleAfter), now)
	if err != nil {
		return sum, fmt.Errorf("recover stale jobs: %w", err)
	}
	sum.Recovered = int(recovered)
	for {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		if maxJobs > 0 && sum.Claimed >= maxJobs {
			break
		}
		now = p.now()
		job, ok, err := p.st.ClaimProcessJob("process", now)
		if err != nil {
			return sum, fmt.Errorf("claim process job: %w", err)
		}
		if !ok {
			break
		}
		sum.Claimed++
		jr := p.runClaimedJob(ctx, job)
		sum.Jobs = append(sum.Jobs, jr)
		switch jr.Status {
		case store.JobStatusSucceeded:
			sum.Succeeded++
		case store.JobStatusFailed:
			sum.Failed++
		default:
			sum.Retried++
		}
	}
	return sum, nil
}

func (p *Processor) runClaimedJob(ctx context.Context, job *store.ProcessJob) JobResult {
	now := p.now()
	jr := JobResult{JobID: job.ID, BatchID: job.BatchID, DeviceID: job.DeviceID, Attempts: job.Attempts}
	maxAttempts := p.cfg.Process.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = 3
	}
	if job.Attempts > maxAttempts {
		msg := fmt.Sprintf("processing attempts exceeded (%d > %d)", job.Attempts, maxAttempts)
		_ = p.st.FailProcessJob(job.ID, nil, msg, true, now)
		_ = p.st.SetIngestBatchError(job.BatchID, msg)
		jr.Status = store.JobStatusFailed
		jr.Error = msg
		return jr
	}
	res, err := p.ProcessDevice(ctx, job.DeviceID)
	if err != nil {
		final := job.Attempts >= maxAttempts
		msg := err.Error()
		if final {
			_ = p.st.FailProcessJob(job.ID, nil, msg, true, now)
			jr.Status = store.JobStatusFailed
		} else {
			base := time.Duration(p.cfg.Process.RetryBackoffSeconds) * time.Second
			if base <= 0 {
				base = 30 * time.Second
			}
			next := now.Add(exponentialBackoff(base, job.Attempts))
			_ = p.st.FailProcessJob(job.ID, &next, msg, false, now)
			jr.Status = store.JobStatusPending
		}
		_ = p.st.SetIngestBatchError(job.BatchID, msg)
		jr.Error = msg
		return jr
	}
	if err := p.st.CompleteProcessJob(job.ID, now); err != nil {
		jr.Status = store.JobStatusFailed
		jr.Error = err.Error()
		return jr
	}
	if err := p.st.MarkIngestBatchProcessed(job.BatchID, now); err != nil {
		jr.Status = store.JobStatusFailed
		jr.Error = err.Error()
		return jr
	}
	jr.Status = store.JobStatusSucceeded
	jr.Result = res
	return jr
}

func exponentialBackoff(base time.Duration, attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > 10 {
		attempt = 10
	}
	d := base * time.Duration(1<<uint(attempt-1))
	if d > time.Hour {
		d = time.Hour
	}
	return d
}

// ProcessDevice materializes the latest archived raw view for a device, runs
// the app scan pipeline and publishes managed note paths if any exist. It is
// usable for explicit reprocessing (for example after redaction rule updates)
// without enqueueing a new batch.
func (p *Processor) ProcessDevice(ctx context.Context, deviceID string) (*DeviceResult, error) {
	mat, err := MaterializeDevice(ctx, p.cfg, p.st, deviceID)
	if err != nil {
		return nil, err
	}
	deviceName := ""
	if dev, derr := p.st.GetDevice(deviceID); derr == nil && dev != nil {
		deviceName = strings.TrimSpace(dev.DeviceName)
	}
	if deviceName == "" {
		deviceName = strings.TrimSpace(p.cfg.DeviceName)
	}
	if deviceName == "" {
		deviceName = deviceID
	}
	appCfg, err := BuildAppConfigForDevice(p.cfg, deviceID, deviceName, mat.ExtraSources)
	if err != nil {
		return nil, err
	}
	a, err := app.OpenWithStore(appCfg, p.cfg.StateDB, p.st)
	if err != nil {
		return nil, err
	}
	defer a.Close()

	scan, err := a.ScanWithOptions(false, app.ScanOptions{Scheduled: p.cfg.Process.Scheduled})
	if err != nil {
		return nil, fmt.Errorf("scan: %w", err)
	}
	res := &DeviceResult{
		DeviceID: deviceID,
		Files:    mat.Files,
		Sources:  mat.Sources,
		Scan:     scan,
	}
	if scan.Conflicts > 0 {
		return res, fmt.Errorf("scan reported %d conflicts/issues", scan.Conflicts)
	}
	message := fmt.Sprintf("s2o-server process %s", deviceID)
	syncRes, serr := a.Sync(ctx, message)
	if serr != nil {
		if strings.Contains(serr.Error(), "no managed notes to sync") {
			return res, nil
		}
		return res, fmt.Errorf("sync: %w", serr)
	}
	res.Sync = syncRes
	res.Published = syncRes != nil && (syncRes.Pushed || syncRes.Committed || syncRes.Status == "pushed" || syncRes.Status == "committed")
	if scan.TagsFailed > 0 {
		return res, fmt.Errorf("tag generation failed for %d session(s)", scan.TagsFailed)
	}
	return res, nil
}

// RetitleDeviceSession regenerates one session title using the configured title
// model, re-renders its managed note, and publishes through the normal sync path.
func (p *Processor) RetitleDeviceSession(ctx context.Context, deviceID, key string) (*app.RetitleResult, *app.SyncResult, error) {
	mat, err := MaterializeDevice(ctx, p.cfg, p.st, deviceID)
	if err != nil {
		return nil, nil, err
	}
	deviceName := ""
	if dev, derr := p.st.GetDevice(deviceID); derr == nil && dev != nil {
		deviceName = strings.TrimSpace(dev.DeviceName)
	}
	if deviceName == "" {
		deviceName = strings.TrimSpace(p.cfg.DeviceName)
	}
	if deviceName == "" {
		deviceName = deviceID
	}
	appCfg, err := BuildAppConfigForDevice(p.cfg, deviceID, deviceName, mat.ExtraSources)
	if err != nil {
		return nil, nil, err
	}
	a, err := app.OpenWithStore(appCfg, p.cfg.StateDB, p.st)
	if err != nil {
		return nil, nil, err
	}
	defer a.Close()
	res, err := a.RetitleSession(key)
	if err != nil {
		return nil, nil, err
	}
	syncRes, serr := a.Sync(ctx, fmt.Sprintf("s2o-server retitle %s %s", deviceID, res.SourceID))
	if serr != nil {
		if strings.Contains(serr.Error(), "no managed notes to sync") {
			return res, nil, nil
		}
		return res, syncRes, fmt.Errorf("sync: %w", serr)
	}
	return res, syncRes, nil
}

// ProcessBatch explicitly materializes and processes one ingest batch. It is
// used by `s2o-server process --batch <id>` and for operational reprocessing.
// On success the batch and its process job (when present) are marked complete.
func (p *Processor) ProcessBatch(ctx context.Context, batchID int64, force bool) (JobResult, error) {
	batch, err := p.st.GetIngestBatchByID(batchID)
	if err != nil {
		return JobResult{}, fmt.Errorf("get ingest batch %d: %w", batchID, err)
	}
	jr := JobResult{BatchID: batch.ID, DeviceID: batch.DeviceID}
	job, jerr := p.st.GetProcessJobByBatch(batchID)
	if jerr == nil {
		jr.JobID = job.ID
		jr.Attempts = job.Attempts
		if job.Status == store.JobStatusSucceeded && !force {
			jr.Status = store.JobStatusSucceeded
			return jr, nil
		}
	} else if !errors.Is(jerr, store.ErrNotFound) {
		return jr, jerr
	}
	now := p.now()
	res, err := p.ProcessDevice(ctx, batch.DeviceID)
	if err != nil {
		jr.Status = store.JobStatusFailed
		jr.Error = err.Error()
		if job != nil {
			_ = p.st.FailProcessJob(job.ID, nil, err.Error(), false, now)
			jr.Status = store.JobStatusPending
			jr.Error = err.Error()
		}
		_ = p.st.SetIngestBatchError(batch.ID, err.Error())
		return jr, err
	}
	jr.Result = res
	if job != nil {
		if err := p.st.CompleteProcessJob(job.ID, now); err != nil {
			return jr, err
		}
	}
	if err := p.st.MarkIngestBatchProcessed(batch.ID, now); err != nil {
		return jr, err
	}
	jr.Status = store.JobStatusSucceeded
	return jr, nil
}
