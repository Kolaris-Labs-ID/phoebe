package uploads

import (
	"os"
	"testing"

	"phoebe/internal/config"
	"phoebe/internal/ids"
	"phoebe/internal/testutil"
)

// A merged app recording (3 × 1.3 s, playable 3900 ms, stts sum 4416 ms) under a 4 s limit: verification accepts
// it on the playable duration, stores that duration and reserves its seconds.
func TestMergedRecordingAcceptedAndReservedOnPlayableDuration(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.MaxAudioSeconds = 4 })
	b, err := os.ReadFile("../audio/testdata/merged_3seg.m4a")
	if err != nil {
		t.Fatal(err)
	}
	u := testutil.CreateUser(t, e.pool, 60)
	mid := testutil.CreateMeeting(t, e.pool, u.ID)
	s := e.create(u.ID, mid, withAuto(input(b, "audio/mp4", 3900), ids.New(), "auto"))
	res, err := e.upload(u.ID, s.ID, b)
	if err != nil || res.Audio == nil || res.Job == nil {
		t.Fatal(res, err)
	}
	if ms := e.scalar(`SELECT duration_ms FROM audio_assets WHERE meeting_id = $1`, mid).(int64); ms != 3900 {
		t.Fatalf("stored duration %d ms, want 3900", ms)
	}
	if n := e.count(`SELECT count(*) FROM quota_reservations WHERE meeting_id = $1 AND status = 'reserved' AND seconds = 4`, mid); n != 1 {
		t.Fatal("want one 4 s reservation", n)
	}
}
