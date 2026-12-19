package overlaydiag

import (
	"context"
	"errors"
	"sort"
	"testing"
	"time"
)

// fakeStore is an in-memory Store. InTx works on a copy and commits it only
// when fn succeeds, so rollback is observable.
type fakeStore struct {
	rows     []Diagnostic
	inactive map[int]bool
	nextID   int64
	failOp   string // "lock", "count", "insert", "trim", "prune"
}

func newFakeStore() *fakeStore { return &fakeStore{inactive: map[int]bool{}} }

var errFake = errors.New("fake store failure")

func (f *fakeStore) InTx(_ context.Context, fn func(tx Tx) error) error {
	tx := &fakeTx{f: f, rows: append([]Diagnostic(nil), f.rows...), nextID: f.nextID}
	if err := fn(tx); err != nil {
		return err
	}
	f.rows, f.nextID = tx.rows, tx.nextID
	return nil
}

func (f *fakeStore) PruneBefore(_ context.Context, cutoff time.Time) (int64, error) {
	var n int64
	f.rows, n = pruneRows(f.rows, cutoff)
	return n, nil
}

func pruneRows(rows []Diagnostic, cutoff time.Time) ([]Diagnostic, int64) {
	kept := rows[:0:0]
	for _, r := range rows {
		if !r.ReceivedAt.Before(cutoff) {
			kept = append(kept, r)
		}
	}
	return kept, int64(len(rows) - len(kept))
}

type fakeTx struct {
	f      *fakeStore
	rows   []Diagnostic
	nextID int64
}

func (t *fakeTx) fail(op string) error {
	if t.f.failOp == op {
		return errFake
	}
	return nil
}

func (t *fakeTx) LockDevice(id int) (bool, error) {
	if err := t.fail("lock"); err != nil {
		return false, err
	}
	return !t.f.inactive[id], nil
}

func (t *fakeTx) CountSince(id int, since time.Time) (int, time.Time, error) {
	if err := t.fail("count"); err != nil {
		return 0, time.Time{}, err
	}
	n, oldest := 0, time.Time{}
	for _, r := range t.rows {
		if r.DeviceId == id && r.ReceivedAt.After(since) {
			n++
			if oldest.IsZero() || r.ReceivedAt.Before(oldest) {
				oldest = r.ReceivedAt
			}
		}
	}
	return n, oldest, nil
}

func (t *fakeTx) Insert(d Diagnostic) (int64, error) {
	if err := t.fail("insert"); err != nil {
		return 0, err
	}
	t.nextID++
	d.Id = t.nextID
	t.rows = append(t.rows, d)
	return d.Id, nil
}

func (t *fakeTx) TrimDevice(id int, keep int) (int64, error) {
	if err := t.fail("trim"); err != nil {
		return 0, err
	}
	var mine, other []Diagnostic
	for _, r := range t.rows {
		if r.DeviceId == id {
			mine = append(mine, r)
		} else {
			other = append(other, r)
		}
	}
	sort.Slice(mine, func(i, j int) bool { return mine[i].Id > mine[j].Id })
	if len(mine) <= keep {
		return 0, nil
	}
	t.rows = append(other, mine[:keep]...)
	return int64(len(mine) - keep), nil
}

func (t *fakeTx) PruneBefore(cutoff time.Time) (int64, error) {
	if err := t.fail("prune"); err != nil {
		return 0, err
	}
	var n int64
	t.rows, n = pruneRows(t.rows, cutoff)
	return n, nil
}

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func newTestService() (*nivekOverlayDiagServiceImpl, *fakeStore, *clock) {
	st := newFakeStore()
	clk := &clock{t: time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)}
	return newService(st, clk.now), st, clk
}

func TestSubmitStoresSanitizedUpload(t *testing.T) {
	svc, st, clk := newTestService()
	rec, err := svc.Submit(context.Background(), 7, Upload{
		OverlayVersion: "0.9.1",
		OS:             "Linux",
		Logs:           "PASS oauth:abc123\nconnected",
	})
	if err != nil {
		t.Fatalf("Submit: %v", err)
	}
	if rec.Id != 1 || !rec.ReceivedAt.Equal(clk.t) {
		t.Errorf("receipt = %+v", rec)
	}
	if len(st.rows) != 1 {
		t.Fatalf("stored %d rows", len(st.rows))
	}
	got := st.rows[0]
	if got.DeviceId != 7 || got.OverlayVersion != "0.9.1" || got.OS != "Linux" {
		t.Errorf("row = %+v", got)
	}
	if got.Logs != "PASS oauth:[REDACTED]\nconnected" {
		t.Errorf("Logs = %q", got.Logs)
	}
}

func TestSubmitRejectsInvalidWithoutStoring(t *testing.T) {
	svc, st, _ := newTestService()
	_, err := svc.Submit(context.Background(), 7, Upload{Logs: "  "})
	if !errors.Is(err, ErrInvalidUpload) {
		t.Fatalf("err = %v", err)
	}
	if len(st.rows) != 0 {
		t.Errorf("stored %d rows", len(st.rows))
	}
}

func TestSubmitInactiveDevice(t *testing.T) {
	svc, st, _ := newTestService()
	st.inactive[7] = true
	_, err := svc.Submit(context.Background(), 7, Upload{Logs: "x"})
	if !errors.Is(err, ErrDeviceInactive) {
		t.Fatalf("err = %v", err)
	}
	if len(st.rows) != 0 {
		t.Errorf("stored %d rows", len(st.rows))
	}
}

func TestSubmitRateLimitPerDevice(t *testing.T) {
	svc, st, clk := newTestService()
	ctx := context.Background()
	start := clk.t
	for i := 0; i < UploadsPerWindow; i++ {
		clk.t = start.Add(time.Duration(i) * time.Minute)
		if _, err := svc.Submit(ctx, 7, Upload{Logs: "x"}); err != nil {
			t.Fatalf("upload %d: %v", i, err)
		}
	}

	clk.t = start.Add(10 * time.Minute)
	_, err := svc.Submit(ctx, 7, Upload{Logs: "x"})
	var rerr *RateLimitError
	if !errors.As(err, &rerr) || !errors.Is(err, ErrRateLimited) {
		t.Fatalf("err = %v, want RateLimitError", err)
	}
	// The oldest upload in the window (at start) leaves it at start+1h.
	if rerr.RetryAfter != 50*time.Minute {
		t.Errorf("RetryAfter = %s, want 50m", rerr.RetryAfter)
	}
	if len(st.rows) != UploadsPerWindow {
		t.Errorf("stored %d rows", len(st.rows))
	}

	// Another device is not affected.
	if _, err := svc.Submit(ctx, 8, Upload{Logs: "x"}); err != nil {
		t.Errorf("other device: %v", err)
	}

	// Once the oldest upload leaves the window, the device may upload again.
	clk.t = start.Add(RateWindow)
	if _, err := svc.Submit(ctx, 7, Upload{Logs: "x"}); err != nil {
		t.Errorf("after window: %v", err)
	}
}

func TestSubmitRetention(t *testing.T) {
	svc, st, clk := newTestService()
	ctx := context.Background()
	now := clk.t
	st.rows = []Diagnostic{
		{Id: 1, DeviceId: 9, ReceivedAt: now.Add(-Retention - time.Minute)}, // expired, other device
		{Id: 2, DeviceId: 9, ReceivedAt: now.Add(-Retention + time.Minute)}, // still in retention
	}
	st.nextID = 2
	if _, err := svc.Submit(ctx, 7, Upload{Logs: "x"}); err != nil {
		t.Fatal(err)
	}
	ids := map[int64]bool{}
	for _, r := range st.rows {
		ids[r.Id] = true
	}
	if ids[1] || !ids[2] || !ids[3] {
		t.Errorf("rows after prune = %v, want {2,3}", ids)
	}
}

func TestSubmitCapsRowsPerDevice(t *testing.T) {
	svc, st, clk := newTestService()
	// Fill past the cap with uploads older than the rate window but inside
	// retention.
	for i := 1; i <= MaxRowsPerDevice; i++ {
		st.rows = append(st.rows, Diagnostic{Id: int64(i), DeviceId: 7, ReceivedAt: clk.t.Add(-48*time.Hour + time.Duration(i)*time.Minute)})
	}
	st.nextID = MaxRowsPerDevice
	rec, err := svc.Submit(context.Background(), 7, Upload{Logs: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if len(st.rows) != MaxRowsPerDevice {
		t.Fatalf("device has %d rows, want %d", len(st.rows), MaxRowsPerDevice)
	}
	for _, r := range st.rows {
		if r.Id == 1 {
			t.Errorf("oldest row survived the cap")
		}
	}
	if !containsID(st.rows, rec.Id) {
		t.Errorf("new row %d missing", rec.Id)
	}
}

func containsID(rows []Diagnostic, id int64) bool {
	for _, r := range rows {
		if r.Id == id {
			return true
		}
	}
	return false
}

func TestSubmitStoreFailureRollsBack(t *testing.T) {
	for _, op := range []string{"lock", "count", "insert", "trim", "prune"} {
		t.Run(op, func(t *testing.T) {
			svc, st, _ := newTestService()
			st.failOp = op
			_, err := svc.Submit(context.Background(), 7, Upload{Logs: "x"})
			if !errors.Is(err, errFake) {
				t.Fatalf("err = %v", err)
			}
			if len(st.rows) != 0 {
				t.Errorf("stored %d rows after failure", len(st.rows))
			}
		})
	}
}

func TestPruneExpired(t *testing.T) {
	svc, st, clk := newTestService()
	st.rows = []Diagnostic{
		{Id: 1, ReceivedAt: clk.t.Add(-Retention - time.Second)},
		{Id: 2, ReceivedAt: clk.t.Add(-time.Hour)},
	}
	n, err := svc.PruneExpired(context.Background())
	if err != nil || n != 1 || len(st.rows) != 1 || st.rows[0].Id != 2 {
		t.Fatalf("n=%d err=%v rows=%+v", n, err, st.rows)
	}
}
