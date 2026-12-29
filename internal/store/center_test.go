package store

import (
	"errors"
	"path/filepath"
	"testing"
)

func TestCenterArchiveAndFailurePersistence(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	batchID, duplicate, err := st.RecordIngestArchive(IngestArchiveInput{
		Batch: IngestBatch{
			DeviceID:     "dev-1",
			DeviceName:   "laptop",
			BundleSHA256: "abc123",
			Slot:         "20261229T1200",
			CapturedAt:   "2026-12-29T12:00:00+08:00",
			ArchivePath:  "bundles/dev-1/abc123.tar.gz",
			ManifestJSON: `{"schema_version":1}`,
		},
		Files: []RawFile{
			{DeviceID: "dev-1", SourceID: "pi-main", Agent: "pi", RelativePath: "a.jsonl", SHA256: "filehash-a", Size: 10},
			{DeviceID: "dev-1", SourceID: "pi-main", Agent: "pi", RelativePath: "b.jsonl", SHA256: "filehash-b", Size: 20},
		},
		Blobs: []RawBlob{
			{SHA256: "filehash-a", Size: 10, Path: "blobs/fi/filehash-a"},
			{SHA256: "filehash-b", Size: 20, Path: "blobs/fi/filehash-b"},
		},
	})
	if err != nil || duplicate || batchID == 0 {
		t.Fatalf("RecordIngestArchive: id=%d duplicate=%v err=%v", batchID, duplicate, err)
	}
	b, err := st.GetIngestBatch("dev-1", "abc123")
	if err != nil {
		t.Fatal(err)
	}
	if b.ID != batchID || b.Status != IngestStatusArchived || b.FileCount != 2 {
		t.Fatalf("batch: %+v", b)
	}
	b2, err := st.GetIngestBatch("dev-1", "none")
	if !errors.Is(err, ErrNotFound) || b2 != nil {
		t.Fatalf("missing batch: batch=%v err=%v", b2, err)
	}
	files, err := st.ListRawFiles("dev-1")
	if err != nil || len(files) != 2 || files[0].LatestBatchID != batchID {
		t.Fatalf("files: %+v err=%v", files, err)
	}
	if other, _ := st.ListRawFiles("dev-2"); len(other) != 0 {
		t.Fatalf("device filter failed: %+v", other)
	}
	blobs, err := st.ListRawBlobs()
	if err != nil || len(blobs) != 2 {
		t.Fatalf("blobs: %+v err=%v", blobs, err)
	}
	jobs, err := st.ListProcessJobs(JobStatusPending)
	if err != nil || len(jobs) != 1 || jobs[0].BatchID != batchID || jobs[0].Kind != "process" {
		t.Fatalf("jobs: %+v err=%v", jobs, err)
	}
	dev, err := st.GetDevice("dev-1")
	if err != nil || dev.DeviceName != "laptop" || dev.LastBundleSHA != "abc123" || dev.LastSlot != "20261229T1200" {
		t.Fatalf("device: %+v err=%v", dev, err)
	}

	// Duplicate archive is idempotent and returns the existing ID.
	dupID, duplicate, err := st.RecordIngestArchive(IngestArchiveInput{
		Batch: IngestBatch{DeviceID: "dev-1", BundleSHA256: "abc123", Status: IngestStatusArchived},
		Files: []RawFile{{DeviceID: "dev-1", SourceID: "pi-main", RelativePath: "c.jsonl", SHA256: "filehash-c", Size: 1}},
	})
	if err != nil || !duplicate || dupID != batchID {
		t.Fatalf("duplicate: id=%d duplicate=%v err=%v", dupID, duplicate, err)
	}
	if files, _ := st.ListRawFiles("dev-1"); len(files) != 2 {
		t.Fatalf("duplicate changed files: %+v", files)
	}
	if jobs, _ := st.ListProcessJobs(""); len(jobs) != 1 {
		t.Fatalf("duplicate changed jobs: %+v", jobs)
	}

	// Failure batch is quarantined, audited, and does not create raw/jobs.
	failID, err := st.RecordIngestFailure(IngestBatch{
		DeviceID:     "dev-2",
		DeviceName:   "phone",
		BundleSHA256: "badsha",
		Slot:         "20261229T1200",
		ArchivePath:  "dev-2/badsha-bad.tar.gz",
		Error:        "corrupt gzip",
	})
	if err != nil || failID == 0 {
		t.Fatalf("RecordIngestFailure: id=%d err=%v", failID, err)
	}
	fb, err := st.GetIngestBatch("dev-2", "badsha")
	if err != nil || fb.Status != IngestStatusQuarantined || fb.Error != "corrupt gzip" || fb.FileCount != 0 {
		t.Fatalf("failure batch: %+v err=%v", fb, err)
	}
	if files, _ := st.ListRawFiles("dev-2"); len(files) != 0 {
		t.Fatalf("failure wrote raw files: %+v", files)
	}
	if jobs, _ := st.ListProcessJobs(""); len(jobs) != 1 {
		t.Fatalf("failure wrote jobs: %+v", jobs)
	}
	batches, err := st.ListIngestBatches()
	if err != nil || len(batches) != 2 {
		t.Fatalf("batches: %+v err=%v", batches, err)
	}
	devs, err := st.ListDevices()
	if err != nil || len(devs) != 2 {
		t.Fatalf("devices: %+v err=%v", devs, err)
	}
	// Unfiltered job listing works.
	allJobs, err := st.ListProcessJobs("")
	if err != nil || len(allJobs) != 1 {
		t.Fatalf("all jobs: %+v err=%v", allJobs, err)
	}
}
