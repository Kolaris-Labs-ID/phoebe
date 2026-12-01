package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"os"
	"strings"
	"testing"

	"phoebe/internal/apperr"
)

func probeBytes(b []byte) (string, int64, error) {
	return Probe(bytes.NewReader(b), int64(len(b)))
}

func wantCode(t *testing.T, err error, code apperr.Code) {
	t.Helper()
	var ae *apperr.Error
	if !errors.As(err, &ae) || ae.Code != code {
		t.Fatalf("err = %v, want %s", err, code)
	}
}

func wantOK(t *testing.T, b []byte, ct string, minMS, maxMS int64) {
	t.Helper()
	gotCT, d, err := probeBytes(b)
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if gotCT != ct || d < minMS || d > maxMS {
		t.Fatalf("got %s %d ms, want %s in [%d,%d]", gotCT, d, ct, minMS, maxMS)
	}
}

func riffChunk(id string, body []byte) []byte {
	b := make([]byte, 8, 8+len(body)+1)
	copy(b, id)
	binary.LittleEndian.PutUint32(b[4:], uint32(len(body)))
	b = append(b, body...)
	if len(body)%2 == 1 {
		b = append(b, 0)
	}
	return b
}

func fmtChunk(format, channels uint16, rate uint32, bits uint16) []byte {
	body := make([]byte, 16)
	align := channels * bits / 8
	binary.LittleEndian.PutUint16(body[0:], format)
	binary.LittleEndian.PutUint16(body[2:], channels)
	binary.LittleEndian.PutUint32(body[4:], rate)
	binary.LittleEndian.PutUint32(body[8:], rate*uint32(align))
	binary.LittleEndian.PutUint16(body[12:], align)
	binary.LittleEndian.PutUint16(body[14:], bits)
	return riffChunk("fmt ", body)
}

func riff(chunks ...[]byte) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WAVE")
	for _, c := range chunks {
		b = append(b, c...)
	}
	binary.LittleEndian.PutUint32(b[4:], uint32(len(b)-8))
	return b
}

// pcm16 is 16-bit mono 8 kHz: 16 bytes per ms.
func pcm16(ms int) []byte {
	return riff(fmtChunk(1, 1, 8000, 16), riffChunk("data", make([]byte, ms*16)))
}

func TestProbeWAV(t *testing.T) {
	wantOK(t, pcm16(2000), WAV, 2000, 2000)
	wantOK(t, riff(fmtChunk(3, 2, 48000, 32), riffChunk("data", make([]byte, 48000*8*3/2))), WAV, 1500, 1500)
	wantOK(t, riff(fmtChunk(0xFFFE, 1, 8000, 16), riffChunk("data", make([]byte, 32000))), WAV, 2000, 2000)
	wantOK(t, riff(fmtChunk(1, 1, 8000, 16), riffChunk("fact", []byte{1, 2, 3}), riffChunk("LIST", make([]byte, 10)), riffChunk("data", make([]byte, 32000))), WAV, 2000, 2000)
	wantOK(t, riff(fmtChunk(1, 1, 8000, 16), riffChunk("data", make([]byte, 32000)), riffChunk("LIST", make([]byte, 21)), riffChunk("id3 ", make([]byte, 7))), WAV, 2000, 2000)
	wantOK(t, riff(fmtChunk(1, 1, 1000, 8), riffChunk("data", make([]byte, 1501))), WAV, 1501, 1501)

	_, _, err := probeBytes(pcm16(999))
	wantCode(t, err, apperr.AudioEmpty)

	b := pcm16(2000)
	binary.LittleEndian.PutUint32(b[40:], 64000)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(pcm16(2000)[:44+16000])
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(append(pcm16(2000), make([]byte, 100)...))
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(append(pcm16(2000), riffChunk("junk", make([]byte, 4))...))
	wantCode(t, err, apperr.AudioCorrupt)

	b = pcm16(2000)
	binary.LittleEndian.PutUint32(b[28:], 0)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	b = pcm16(2000)
	binary.LittleEndian.PutUint32(b[28:], 1000)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(riff(fmtChunk(2, 1, 8000, 4), riffChunk("data", make([]byte, 8000))))
	wantCode(t, err, apperr.AudioUnsupported)

	_, _, err = probeBytes(riff(fmtChunk(1, 1, 8000, 16)))
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(riff(riffChunk("data", make([]byte, 32000))))
	wantCode(t, err, apperr.AudioCorrupt)
}

func TestProbeDurationLimitBoundary(t *testing.T) {
	const max = 7_200_000
	for _, tc := range []struct {
		ms      int
		tooLong bool
	}{{max, false}, {max + 1, true}} {
		_, d, err := probeBytes(riff(fmtChunk(1, 1, 1000, 8), riffChunk("data", make([]byte, tc.ms))))
		if err != nil || d != int64(tc.ms) {
			t.Fatalf("probe %d: %d %v", tc.ms, d, err)
		}
		err = CheckDuration(d, max)
		if !tc.tooLong {
			if err != nil {
				t.Fatalf("%d ms: %v", tc.ms, err)
			}
			continue
		}
		wantCode(t, err, apperr.AudioTooLong)
		var ae *apperr.Error
		errors.As(err, &ae)
		if ae.Details["duration_ms"] != int64(max+1) || ae.Details["max_duration_ms"] != int64(max) {
			t.Fatalf("details = %v", ae.Details)
		}
	}
}

// MPEG-1 Layer III, 128 kbps, 48 kHz, mono: 384-byte frames of 24 ms.
func mp3Frame() []byte {
	f := make([]byte, 384)
	copy(f, []byte{0xFF, 0xFB, 0x94, 0xC0})
	return f
}

func mp3Frames(n int) []byte {
	var b []byte
	for range n {
		b = append(b, mp3Frame()...)
	}
	return b
}

func xingFrame(frames uint32) []byte {
	f := mp3Frame()
	copy(f[4+17:], "Xing")
	binary.BigEndian.PutUint32(f[4+17+4:], 1)
	binary.BigEndian.PutUint32(f[4+17+8:], frames)
	return f
}

func id3v2(body int) []byte {
	h := []byte("ID3\x04\x00\x00")
	h = append(h, byte(body>>21&0x7F), byte(body>>14&0x7F), byte(body>>7&0x7F), byte(body&0x7F))
	return append(h, make([]byte, body)...)
}

func TestProbeMP3(t *testing.T) {
	wantOK(t, mp3Frames(84), MP3, 2016, 2016)

	tag := append([]byte("TAG"), make([]byte, 125)...)
	b := append(id3v2(300), mp3Frames(84)...)
	wantOK(t, append(b, tag...), MP3, 2016, 2016)

	b = append(mp3Frames(40), []byte("garbage\xff\x00junk")...)
	wantOK(t, append(b, mp3Frames(44)...), MP3, 2016, 2016)

	wantOK(t, append(mp3Frames(84), mp3Frame()[:100]...), MP3, 2016, 2016)

	wantOK(t, append(xingFrame(84), mp3Frames(84)...), MP3, 2016, 2016)

	_, _, err := probeBytes(append(xingFrame(200), mp3Frames(84)...))
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(mp3Frames(10))
	wantCode(t, err, apperr.AudioEmpty)

	_, _, err = probeBytes(append(mp3Frame(), make([]byte, 2000)...))
	wantCode(t, err, apperr.AudioCorrupt)

	_, _, err = probeBytes(append(id3v2(50), make([]byte, 2000)...))
	wantCode(t, err, apperr.AudioCorrupt)

	b = id3v2(50)
	b[6] = 0x80
	_, _, err = probeBytes(append(b, mp3Frames(84)...))
	wantCode(t, err, apperr.AudioCorrupt)

	b = mp3Frames(84)
	b[2] = 0xF4
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioUnsupported)
}

func fixture(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestProbeM4A(t *testing.T) {
	wantOK(t, fixture(t, "tone.m4a"), M4A, 3000, 3100)
	wantOK(t, fixture(t, "tone_moov_end.m4a"), M4A, 3000, 3100)

	for name, code := range map[string]apperr.Code{
		"tone_truncated.m4a": apperr.AudioCorrupt,
		"tone_bad_mdhd.m4a":  apperr.AudioCorrupt,
		"video.mp4":          apperr.AudioUnsupported,
	} {
		_, _, err := probeBytes(fixture(t, name))
		if err == nil {
			t.Fatalf("%s: no error", name)
		}
		wantCode(t, err, code)
	}

	b := fixture(t, "tone.m4a")
	i := bytes.Index(b, []byte("mdhd")) + 4 + 4 + 8
	binary.BigEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:])*100)
	_, _, err := probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	b = fixture(t, "tone.m4a")
	i = bytes.Index(b, []byte("mp4a"))
	copy(b[i:], "alac")
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioUnsupported)

	b = fixture(t, "tone.m4a")
	i = bytes.Index(b, []byte("stsz")) + 4 + 8
	binary.BigEndian.PutUint32(b[i:], binary.BigEndian.Uint32(b[i:])+1)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	b = fixture(t, "tone.m4a")
	_, _, err = probeBytes(append(b, 1, 2, 3))
	wantCode(t, err, apperr.AudioCorrupt)
}

// merged_3seg.m4a is three 1.3 s AAC segments (16 kHz mono, 24 kbps) merged the way the app's SegmentMerger
// does it (AVMutableComposition + passthrough export): elst = 3 × 20800 ticks at media_time 0/23552/47104,
// stts = 69 × 1024 = 70656 ticks (4416 ms), mvhd/mdhd timescale 16000. AVURLAsset and ffprobe report 3.9 s.
const (
	mergedPlayableMS = 3900
	mergedSttsMS     = 4416
	mergedMediaTicks = 70656
)

type edit struct {
	dur       uint64
	mediaTime int64
	rate      uint32
}

const rate1 = 1 << 16

var mergedEdits = []edit{{20800, 0, rate1}, {20800, 23552, rate1}, {20800, 47104, rate1}}

// withElst replaces the merged fixture's elst and fixes its ancestors' sizes. mdat precedes moov, so chunk
// offsets stay valid.
func withElst(t *testing.T, version byte, count uint32, edits ...edit) []byte {
	t.Helper()
	b := fixture(t, "merged_3seg.m4a")
	body := []byte{version, 0, 0, 0}
	body = binary.BigEndian.AppendUint32(body, count)
	for _, e := range edits {
		if version == 1 {
			body = binary.BigEndian.AppendUint64(body, e.dur)
			body = binary.BigEndian.AppendUint64(body, uint64(e.mediaTime))
		} else {
			body = binary.BigEndian.AppendUint32(body, uint32(e.dur))
			body = binary.BigEndian.AppendUint32(body, uint32(int32(e.mediaTime)))
		}
		body = binary.BigEndian.AppendUint32(body, e.rate)
	}
	i := bytes.LastIndex(b, []byte("elst")) - 4
	old := int(binary.BigEndian.Uint32(b[i:]))
	elst := append(binary.BigEndian.AppendUint32(nil, uint32(8+len(body))), "elst"...)
	elst = append(elst, body...)
	out := append(append(append([]byte{}, b[:i]...), elst...), b[i+old:]...)
	for _, typ := range []string{"moov", "trak", "edts"} {
		j := bytes.LastIndex(out[:i], []byte(typ)) - 4
		binary.BigEndian.PutUint32(out[j:], uint32(int(binary.BigEndian.Uint32(out[j:]))+len(elst)-old))
	}
	return out
}

func TestProbeM4AEditList(t *testing.T) {
	_, d, err := probeBytes(fixture(t, "merged_3seg.m4a"))
	if err != nil || d != mergedPlayableMS {
		t.Fatalf("merged fixture: %d ms %v, want playable %d (stts sum is %d)", d, err, mergedPlayableMS, mergedSttsMS)
	}
	if err := CheckDuration(d, mergedPlayableMS); err != nil {
		t.Fatalf("playable at the limit must pass although the stts sum exceeds it: %v", err)
	}
	wantOK(t, fixture(t, "tone_moov_end.m4a"), M4A, 3000, 3000)

	b := fixture(t, "merged_3seg.m4a")
	copy(b[bytes.LastIndex(b, []byte("edts")):], "free")
	wantOK(t, b, M4A, mergedSttsMS, mergedSttsMS)

	b = fixture(t, "merged_3seg.m4a")
	i := bytes.LastIndex(b, []byte("mvhd")) + 4 + 12
	binary.BigEndian.PutUint32(b[i:], 0)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	n := uint32(len(mergedEdits))
	last := mergedEdits[2]
	for _, c := range []struct {
		name    string
		version byte
		count   uint32
		edits   []edit
		wantMS  int64
		code    apperr.Code
	}{
		{"v0 rebuilt", 0, n, mergedEdits, mergedPlayableMS, ""},
		{"v1", 1, n, mergedEdits, mergedPlayableMS, ""},
		{"leading empty edit not counted", 0, n + 1, append([]edit{{8000, -1, rate1}}, mergedEdits...), mergedPlayableMS, ""},
		{"empty edits between and after", 1, n + 2, []edit{mergedEdits[0], {16000, -1, rate1}, mergedEdits[1], mergedEdits[2], {1, -1, 0}}, mergedPlayableMS, ""},
		{"zero entries falls back to stts", 0, 0, nil, mergedSttsMS, ""},
		{"only empty edits", 0, 1, []edit{{64000, -1, rate1}}, 0, apperr.AudioCorrupt},
		{"edit ending at media end", 0, 1, []edit{{mergedMediaTicks - 1000, 1000, rate1}}, 4353, ""},
		{"rate 2", 0, n, []edit{mergedEdits[0], {20800, 23552, 2 << 16}, last}, 0, apperr.AudioCorrupt},
		{"dwell", 1, n, []edit{mergedEdits[0], mergedEdits[1], {20800, 47104, 0}}, 0, apperr.AudioCorrupt},
		{"rate fraction", 0, n, []edit{mergedEdits[0], mergedEdits[1], {20800, 47104, rate1 | 0x8000}}, 0, apperr.AudioCorrupt},
		{"sub-sample edits count one sample each", 0, 100, tinyEdits, 6400, ""},
		{"huge entry count", 0, 0xFFFFFFFF, mergedEdits, 0, apperr.AudioCorrupt},
		{"entry count past box", 1, n + 1, mergedEdits, 0, apperr.AudioCorrupt},
		{"segment_duration past media v0", 0, 1, []edit{{0xFFFFFFFF, 0, rate1}}, 0, apperr.AudioCorrupt},
		{"segment_duration overflow v1", 1, 1, []edit{{math.MaxUint64, 0, rate1}}, 0, apperr.AudioCorrupt},
		{"media end overshoot of one movie tick", 0, n, []edit{mergedEdits[0], mergedEdits[1], {20800, mergedMediaTicks - 20800 + 1, rate1}}, mergedPlayableMS, ""},
		{"media_time past media end", 0, n, []edit{mergedEdits[0], mergedEdits[1], {20800, mergedMediaTicks - 20800 + 2, rate1}}, 0, apperr.AudioCorrupt},
		{"media_time huge v1", 1, 1, []edit{{20800, math.MaxInt64, rate1}}, 0, apperr.AudioCorrupt},
		{"negative media_time", 0, 1, []edit{{20800, -2, rate1}}, 0, apperr.AudioCorrupt},
		{"unknown version", 2, n, mergedEdits, 0, apperr.AudioCorrupt},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, d, err := probeBytes(withElst(t, c.version, c.count, c.edits...))
			if c.code != "" {
				wantCode(t, err, c.code)
				return
			}
			if err != nil || d != c.wantMS {
				t.Fatalf("got %d ms %v, want %d", d, err, c.wantMS)
			}
		})
	}

	// mvhd 600: the edit from the priming to the media end (69632 ticks = 2611.2 movie ticks) is written rounded up.
	b = withElst(t, 0, 1, edit{2612, 1024, rate1})
	setU32(b, "mvhd", 12, 600)
	wantOK(t, b, M4A, 4353, 4353)
	b = withElst(t, 0, 1, edit{2613, 1024, rate1})
	setU32(b, "mvhd", 12, 600)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	// Each edit fits a 3.45e9-tick media once converted from the huge movie timescale; their sum wraps uint64.
	b = withElst(t, 1, 2, edit{1 << 62, 0, rate1}, edit{3<<62 + 2*math.MaxUint32, 0, rate1})
	setU32(b, "mvhd", 12, math.MaxUint32)
	setU32(b, "mdhd", 12, 1)
	setU32(b, "mdhd", 16, 69*50_000_000)
	setU32(b, "stts", 12, 50_000_000)
	_, _, err = probeBytes(b)
	wantCode(t, err, apperr.AudioCorrupt)

	for _, c := range []struct{ typ, parents string }{{"elst", "moov trak edts"}, {"edts", "moov trak"}} {
		b := fixture(t, "merged_3seg.m4a")
		i := bytes.LastIndex(b, []byte(c.typ)) - 4
		end := i + int(binary.BigEndian.Uint32(b[i:]))
		_, _, err := probeBytes(grow(b, end, b[i:end], strings.Fields(c.parents)...))
		wantCode(t, err, apperr.AudioCorrupt)
	}

	for frees, ok := range map[int]bool{maxChildren - 1: true, maxChildren: false} {
		b := fixture(t, "merged_3seg.m4a")
		pad := bytes.Repeat([]byte{0, 0, 0, 8, 'f', 'r', 'e', 'e'}, frees)
		_, d, err := probeBytes(grow(b, bytes.LastIndex(b, []byte("elst"))-4, pad, "moov", "trak", "edts"))
		if ok && (err != nil || d != mergedPlayableMS) {
			t.Fatalf("%d free boxes + elst: %d ms %v", frees, d, err)
		}
		if !ok {
			wantCode(t, err, apperr.AudioCorrupt)
		}
	}
}

var tinyEdits = func() []edit {
	es := make([]edit, 100)
	for i := range es {
		es[i] = edit{1, 0, rate1}
	}
	return es
}()

// setU32 overwrites the uint32 at off in the content of the last typ box.
func setU32(b []byte, typ string, off int, v uint32) {
	binary.BigEndian.PutUint32(b[bytes.LastIndex(b, []byte(typ))+4+off:], v)
}

// grow inserts data at offset at and enlarges the named ancestor boxes (the last of each type before at).
func grow(b []byte, at int, data []byte, parents ...string) []byte {
	out := append(append(append([]byte{}, b[:at]...), data...), b[at:]...)
	for _, p := range parents {
		j := bytes.LastIndex(out[:at], []byte(p)) - 4
		binary.BigEndian.PutUint32(out[j:], binary.BigEndian.Uint32(out[j:])+uint32(len(data)))
	}
	return out
}

func FuzzProbeM4A(f *testing.F) {
	for _, name := range []string{"merged_3seg.m4a", "tone.m4a", "tone_moov_end.m4a"} {
		b, err := os.ReadFile("testdata/" + name)
		if err != nil {
			f.Fatal(err)
		}
		f.Add(b)
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		_, d, err := probeBytes(b)
		if err == nil && d < MinDurationMS {
			t.Fatalf("accepted %d ms", d)
		}
	})
}

func TestProbeRealMP3(t *testing.T) {
	wantOK(t, fixture(t, "tone.mp3"), MP3, 3000, 3100)
	b := fixture(t, "tone.mp3")
	_, _, err := probeBytes(b[:len(b)/2])
	wantCode(t, err, apperr.AudioCorrupt)
}

func TestProbeUnsupported(t *testing.T) {
	for _, b := range [][]byte{
		[]byte("OggS\x00\x02\x00\x00\x00\x00\x00\x00\x00\x00"),
		[]byte("fLaC\x00\x00\x00\x22"),
		[]byte("hello"),
		{0xFF, 0xD8, 0xFF, 0xE0, 0, 0x10},
		make([]byte, 4096),
	} {
		_, _, err := probeBytes(b)
		wantCode(t, err, apperr.AudioUnsupported)
	}
	_, _, err := probeBytes(nil)
	wantCode(t, err, apperr.AudioEmpty)
}

func TestNormalizeAndExt(t *testing.T) {
	for in, want := range map[string]string{
		"audio/mp4": M4A, "audio/m4a": M4A, "AUDIO/X-M4A": M4A,
		"audio/mpeg": MP3, "audio/wav": WAV, "audio/x-wav": WAV, "audio/wave; codecs=1": WAV,
	} {
		if got, ok := Normalize(in); !ok || got != want {
			t.Errorf("Normalize(%q) = %q %v", in, got, ok)
		}
	}
	for _, in := range []string{"", "audio/ogg", "video/mp4", "audio/"} {
		if _, ok := Normalize(in); ok {
			t.Errorf("Normalize(%q) ok", in)
		}
	}
	if Ext(M4A) != "m4a" || Ext(MP3) != "mp3" || Ext(WAV) != "wav" || Ext("x") != "" {
		t.Error("Ext")
	}
}
