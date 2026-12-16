package inspect

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/release"
)

func probe(w, h int, minutes float64, audio ...string) Probe {
	p := Probe{Duration: time.Duration(minutes * float64(time.Minute)), Video: []Video{{Codec: "hevc", Width: w, Height: h}}}
	for _, l := range audio {
		p.Audio = append(p.Audio, Track{Codec: "ac3", Language: l})
	}
	return p
}

func TestCheck(t *testing.T) {
	german1080 := Expect{Languages: []release.Language{"de"}, Strict: true, Resolution: 1080, Runtime: 22 * time.Minute}
	tests := []struct {
		name    string
		probe   Probe
		expect  Expect
		problem string // empty: the file passes
		kind    api.ProblemKind
		note    string
	}{
		{"matches", probe(1920, 1080, 22.8, "ger", "eng"), german1080, "", "", "German audio track found"},
		{"wide film is 1080p", probe(1920, 800, 22, "deu"), german1080, "", "", "German audio track found"},
		{"untagged audio is only noted", probe(1920, 1080, 22, "und"), german1080, "", "", "could not be confirmed"},
		{"wrong language", probe(1920, 1080, 22, "jpn"), german1080, "with no German track", api.ProblemAudioLanguage, ""},
		{"wrong language chosen by hand", probe(1920, 1080, 22, "jpn"), Expect{Languages: []release.Language{"de"}, Runtime: 22 * time.Minute}, "", "", "chosen by hand"},
		{"720p claimed as 1080p", probe(1280, 720, 22, "ger"), german1080, "the release claimed 1080p", api.ProblemResolution, ""},
		{"below 720p", probe(720, 576, 22, "ger"), Expect{Languages: []release.Language{"de"}, Strict: true, Runtime: 22 * time.Minute}, "below 720p", api.ProblemResolution, ""},
		{"four episodes in one file", probe(1920, 1080, 104, "ger"), german1080, "holds more than claimed", api.ProblemLength, ""},
		{"sample", probe(1920, 1080, 1, "ger"), german1080, "incomplete or a sample", api.ProblemLength, ""},
		{"no runtime known", probe(1920, 1080, 40, "ger"), Expect{Languages: []release.Language{"de"}, Strict: true}, "", "", "length not checked"},
		{"no video", Probe{Duration: 22 * time.Minute, Audio: []Track{{Language: "ger"}}}, german1080, "no video track", api.ProblemNoVideoTrack, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := Check(tc.probe, tc.expect)
			has := func(list []string, s string) bool {
				return slices.ContainsFunc(list, func(x string) bool { return strings.Contains(x, s) })
			}
			if tc.problem == "" && len(r.Problems) > 0 || tc.problem != "" && !has(r.Problems, tc.problem) || tc.note != "" && !has(r.Notes, tc.note) {
				t.Errorf("Check = problems %q, notes %q; want problem %q, note %q", r.Problems, r.Notes, tc.problem, tc.note)
			}
			if tc.problem != "" && (len(r.Kinds) != len(r.Problems) || !slices.Contains(r.Kinds, tc.kind)) {
				t.Errorf("Check = problems %q of kinds %q; want kind %q", r.Problems, r.Kinds, tc.kind)
			}
		})
	}
}

func TestParse(t *testing.T) {
	out := `{"streams":[{"codec_type":"video","codec_name":"hevc","width":1920,"height":1080},
		{"codec_type":"audio","codec_name":"ac3","tags":{"language":"ger","title":"Surround"}},
		{"codec_type":"subtitle","codec_name":"subrip","tags":{"language":"eng"}},
		{"codec_type":"video","codec_name":"mjpeg","width":600,"height":900}],
		"format":{"duration":"1367.872000"}}`
	p, err := Parse([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Video) != 1 || len(p.Audio) != 1 || p.Audio[0].Language != "ger" || len(p.Subtitles) != 1 || p.Duration.Round(time.Second) != 1368*time.Second {
		t.Errorf("Parse = %+v", p)
	}
}

// A late subtitle can set both the container duration and FFprobe's
// reported video stream duration, even when the picture ends much earlier.
func TestLateSubtitle(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	pr, err := NewProber("ffprobe")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	sub := filepath.Join(dir, "late.srt")
	if err := os.WriteFile(sub, []byte("1\n04:00:00,000 --> 04:00:01,000\nLate\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, seconds, duration string
		wantProblem             bool
	}{
		{"episode", "1440", "24m0s", false},
		{"sample", "60", "1m0s", true},
		{"double episode", "2880", "48m0s", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			file := filepath.Join(dir, tc.name+".mkv")
			gen := exec.Command(ffmpeg, "-v", "error", "-itsoffset", "10", "-f", "lavfi", "-i", "color=s=1280x720:r=1/10:d="+tc.seconds,
				"-f", "lavfi", "-i", "anullsrc=r=8000:cl=mono:d=1440", "-i", sub,
				"-map", "1:a", "-map", "0:v", "-map", "2:s", "-c:v", "mpeg4", "-c:a", "flac", "-metadata:s:a:0", "language=ger", "-c:s", "srt", file)
			if out, err := gen.CombinedOutput(); err != nil {
				t.Fatalf("ffmpeg: %v %s", err, out)
			}
			e := Expect{Runtime: 24 * time.Minute, Languages: []release.Language{"de"}}
			p, err := pr.Probe(t.Context(), file, e.Runtime)
			if err != nil {
				t.Fatal(err)
			}
			r := Check(p, e)
			if r.Duration != tc.duration || !strings.Contains(strings.Join(r.Notes, " "), "4h0m1s") {
				t.Errorf("check = %+v, want %s of video in a 4h0m1s container", r, tc.duration)
			}
			if tc.wantProblem != slices.Contains(r.Kinds, api.ProblemLength) || !tc.wantProblem && len(r.Problems) != 0 {
				t.Errorf("problems = %v, want length problem: %t", r.Problems, tc.wantProblem)
			}
		})
	}
}

// Edited MP4s may still carry packets from before the cut.
func TestDiscardedPreroll(t *testing.T) {
	packets := "-5.000000,0.040000,KD_\n0.000000,0.040000,___\n1439.960000,0.040000,___\n"
	d, err := packetSpan(strings.NewReader(packets), Video{duration: 24 * time.Minute})
	if err != nil || d != 24*time.Minute {
		t.Errorf("video with preroll gave %s, %v", d, err)
	}
}

// An interrupted scan of a long file must not pass as a single episode.
func TestIncompleteVideoScan(t *testing.T) {
	partial := "0.000000,0.040000,K__\n1439.960000,0.040000,___\n"
	for _, tc := range []struct {
		diagnostic string
		declared   time.Duration
	}{
		{"read error\n", 24 * time.Minute},
		{"", 48 * time.Minute},
	} {
		d, err := packetSpan(strings.NewReader(partial+tc.diagnostic), Video{duration: tc.declared})
		if !errors.Is(err, ErrUnreadable) || d != 0 {
			t.Errorf("partial scan with diagnostic %q gave %s, %v", tc.diagnostic, d, err)
		}
	}
}

// TestProbe runs the real FFprobe on a generated file whose name holds a
// colon, as show titles do. It is skipped without FFmpeg.
func TestProbe(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	pr, err := NewProber("ffprobe")
	if err != nil {
		t.Skip(err)
	}
	file := filepath.Join(t.TempDir(), "Show: Title - S01E01.mkv")
	gen := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc=size=1280x720:duration=2", "-f", "lavfi",
		"-i", "sine=duration=2", "-metadata:s:a:0", "language=ger", "-shortest", file)
	if out, err := gen.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg: %v %s", err, out)
	}
	p, err := pr.Probe(context.Background(), file, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Video) != 1 || p.Video[0].Height != 720 || len(p.Audio) != 1 || p.Audio[0].Language != "ger" {
		t.Errorf("Probe = %+v", p)
	}
	broken := filepath.Join(t.TempDir(), "broken.mkv")
	os.WriteFile(broken, []byte("not a video"), 0o600)
	if _, err := pr.Probe(context.Background(), broken, 0); !errors.Is(err, ErrUnreadable) {
		t.Errorf("broken file: %v", err)
	}
}
