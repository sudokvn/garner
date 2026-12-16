// Package inspect reads what a downloaded file actually holds and compares
// it with what its release promised.
package inspect

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sudokvn/garner/internal/api"
	"github.com/sudokvn/garner/internal/release"
)

// probeTimeout bounds all FFprobe work on one file. Files are untrusted
// and may sit on a network share.
const probeTimeout = 2 * time.Minute

// Probe is what FFprobe found in a file.
type Probe struct {
	Duration      time.Duration // container duration
	videoDuration time.Duration // measured when a subtitle may extend the file
	Video         []Video
	Audio         []Track
	Subtitles     []Track
}

type Video struct {
	Codec         string
	Width, Height int
	index         int
	duration      time.Duration // reported by the track, not measured
	fromTag       bool          // a Matroska DURATION tag may give the end timestamp
}

// Track is an audio or subtitle stream. Language is the raw tag, such as
// "ger"; tags are evidence of the spoken language, not proof.
type Track struct {
	Codec    string
	Language string
	Title    string
}

// ErrUnreadable means FFprobe could not make sense of the file: the file,
// not the setup, is at fault.
var ErrUnreadable = errors.New("ffprobe could not read the file")

// Prober runs FFprobe.
type Prober struct{ bin string }

// NewProber finds the ffprobe program, a name in PATH or a path.
func NewProber(bin string) (*Prober, error) {
	p, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("ffprobe not found (%s): install FFmpeg or set ffprobe in the config", bin)
	}
	return &Prober{bin: p}, nil
}

// FFprobe runs without garner's environment, so it never sees API keys,
// and may only open local files, so a crafted file cannot make it fetch anything.
func (p *Prober) command(ctx context.Context, file string, args ...string) *exec.Cmd {
	args = append([]string{"-v", "error", "-protocol_whitelist", "file"}, args...)
	cmd := exec.CommandContext(ctx, p.bin, append(args, "file:"+file)...)
	cmd.Env = []string{}
	return cmd
}

// Probe reads a file's streams. A zero expected runtime skips the length check.
func (p *Prober) Probe(ctx context.Context, file string, runtime time.Duration) (Probe, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := p.command(ctx, file, "-print_format", "json", "-show_format", "-show_streams")
	out, err := cmd.Output()
	if ctx.Err() == context.DeadlineExceeded {
		return Probe{}, fmt.Errorf("ffprobe took longer than %s", probeTimeout)
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) && len(exit.Stderr) > 0 {
			return Probe{}, fmt.Errorf("%w: %s", ErrUnreadable, strings.TrimSpace(string(exit.Stderr)))
		}
		return Probe{}, fmt.Errorf("ffprobe: %w", err)
	}
	info, err := Parse(out)
	if err != nil {
		return Probe{}, err
	}
	if !tooLong(info.Duration, runtime) || len(info.Video) != 1 || len(info.Subtitles) == 0 {
		return info, nil
	}
	v := info.Video[0]
	if v.duration > 0 && v.duration < info.Duration {
		info.videoDuration, err = p.videoLength(ctx, file, v)
		if err != nil {
			return Probe{}, fmt.Errorf("ffprobe measuring video length: %w", err)
		}
	}
	return info, nil
}

// Check the video's own duration against its packets. Stream the output
// so memory use does not depend on the length of the video.
func (p *Prober) videoLength(ctx context.Context, file string, v Video) (time.Duration, error) {
	cmd := p.command(ctx, file, "-select_streams", strconv.Itoa(v.index),
		"-show_entries", "packet=pts_time,duration_time,flags:packet_side_data=", "-of", "csv=p=0")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return 0, err
	}
	// FFprobe may report a read error but exit successfully. Any diagnostic
	// invalidates the measurement, just like missing packet timestamps.
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return 0, err
	}
	span, err := packetSpan(out, v)
	out.Close()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if err != nil {
		return 0, err
	}
	return span, waitErr
}

// Presentation timestamps need not start at zero or arrive in order.
func packetSpan(out io.Reader, v Video) (time.Duration, error) {
	first, last := time.Duration(math.MaxInt64), time.Duration(math.MinInt64)
	scan := bufio.NewScanner(out)
	for scan.Scan() {
		line := scan.Text()
		if line == "" {
			continue
		}
		stamp, rest, _ := strings.Cut(line, ",")
		length, flags, ok := strings.Cut(rest, ",")
		pts, err1 := time.ParseDuration(stamp + "s")
		d, err2 := time.ParseDuration(length + "s")
		if !ok || err1 != nil || err2 != nil || d < 0 || pts > math.MaxInt64-d {
			return 0, fmt.Errorf("%w: could not read video packet times", ErrUnreadable)
		}
		if strings.Contains(flags, "D") {
			continue // discarded preroll is not part of the presentation
		}
		first = min(first, pts)
		last = max(last, pts+d)
	}
	if err := scan.Err(); err != nil {
		return 0, err
	}
	// FFprobe can silently stop at a read error. Never shorten the file
	// on packet evidence alone. Allow for rounding in the track metadata.
	span := last - first
	// FFmpeg writes the final timestamp into Matroska's DURATION tag,
	// which differs from elapsed time when the video has a start offset.
	matchesEnd := v.fromTag && last > 0 && (last-v.duration).Abs() <= time.Second
	if last <= first || span <= 0 || !matchesEnd && (span-v.duration).Abs() > time.Second {
		return 0, fmt.Errorf("%w: video packet times do not match the track duration", ErrUnreadable)
	}
	return span, nil
}

// Matroska's DURATION tag belongs to the track. FFprobe's stream.duration
// can instead be a copy of the container duration, including late subtitles.
func trackDuration(tag, seconds string) (time.Duration, bool) {
	if tag != "" {
		h, rest, _ := strings.Cut(tag, ":")
		m, s, _ := strings.Cut(rest, ":")
		d, err := time.ParseDuration(h + "h" + m + "m" + s + "s")
		if err == nil {
			return d, true
		}
	}
	d, _ := time.ParseDuration(seconds + "s")
	return d, false
}

// Parse reads FFprobe's JSON output.
func Parse(out []byte) (Probe, error) {
	var raw struct {
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
		Streams []struct {
			Index     int               `json:"index"`
			Duration  string            `json:"duration"`
			CodecType string            `json:"codec_type"`
			CodecName string            `json:"codec_name"`
			Width     int               `json:"width"`
			Height    int               `json:"height"`
			Tags      map[string]string `json:"tags"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &raw); err != nil {
		return Probe{}, fmt.Errorf("unreadable ffprobe output: %w", err)
	}
	var p Probe
	if secs, err := strconv.ParseFloat(raw.Format.Duration, 64); err == nil {
		p.Duration = time.Duration(secs * float64(time.Second))
	}
	for _, s := range raw.Streams {
		t := Track{Codec: s.CodecName, Language: s.Tags["language"], Title: s.Tags["title"]}
		switch s.CodecType {
		case "video":
			// Cover art is stored as a video stream too.
			if s.CodecName != "mjpeg" && s.CodecName != "png" {
				v := Video{Codec: s.CodecName, Width: s.Width, Height: s.Height, index: s.Index}
				v.duration, v.fromTag = trackDuration(s.Tags["DURATION"], s.Duration)
				p.Video = append(p.Video, v)
			}
		case "audio":
			p.Audio = append(p.Audio, t)
		case "subtitle":
			p.Subtitles = append(p.Subtitles, t)
		}
	}
	return p, nil
}

// Expect is what the release promised for one file.
type Expect struct {
	// Languages are acceptable audio languages; one must be present.
	Languages []release.Language
	// Strict makes a missing language a problem; otherwise, as for a
	// release chosen by hand, it is only noted.
	Strict bool
	// Resolution is the resolution the release claimed; 0 if unknown.
	Resolution release.Resolution
	// Runtime is the expected length of the episodes; 0 if unknown.
	Runtime time.Duration
}

func tooLong(duration, runtime time.Duration) bool {
	return runtime > 0 && duration > runtime*3/2+5*time.Minute
}

// Check compares a file with what its release promised.
func Check(p Probe, e Expect) api.FileCheck {
	r := api.FileCheck{Audio: languages(p.Audio), Subtitles: languages(p.Subtitles)}
	if p.videoDuration > 0 {
		if p.videoDuration.Round(time.Second) != p.Duration.Round(time.Second) {
			r.Notes = append(r.Notes, fmt.Sprintf("the container reports %s; the video runs %s",
				p.Duration.Round(time.Second), p.videoDuration.Round(time.Second)))
		}
		p.Duration = p.videoDuration
	}
	if p.Duration > 0 {
		r.Duration = p.Duration.Round(time.Second).String()
	}

	if len(p.Video) == 0 {
		r.AddProblem(api.ProblemNoVideoTrack, "the file has no video track")
	} else {
		v := p.Video[0]
		class := api.ResolutionClass(v.Width, v.Height)
		r.Resolution = fmt.Sprintf("%dx%d", v.Width, v.Height)
		switch {
		case class < 720:
			r.AddProblem(api.ProblemResolution, fmt.Sprintf("the video is %s, below 720p", r.Resolution))
		case class >= 2160 && e.Resolution < 2160:
			r.AddProblem(api.ProblemResolution, fmt.Sprintf("the video is %s; garner does not take 2160p yet", r.Resolution))
		case e.Resolution >= 1080 && class < 1080:
			r.AddProblem(api.ProblemResolution, fmt.Sprintf("the video is %s, but the release claimed %s", r.Resolution, e.Resolution))
		}
	}

	checkAudio(&r, p, e)

	switch {
	case e.Runtime == 0 || p.Duration == 0:
		r.Notes = append(r.Notes, "length not checked: TVDB lists no runtime")
	case tooLong(p.Duration, e.Runtime):
		r.AddProblem(api.ProblemLength, fmt.Sprintf("the file runs %s, but the episodes run about %s; it holds more than claimed",
			r.Duration, e.Runtime.Round(time.Minute)))
	case p.Duration < e.Runtime/2:
		r.AddProblem(api.ProblemLength, fmt.Sprintf("the file runs %s, but the episodes run about %s; it is incomplete or a sample",
			r.Duration, e.Runtime.Round(time.Minute)))
	}
	return r
}

func checkAudio(r *api.FileCheck, p Probe, e Expect) {
	if len(p.Audio) == 0 {
		r.AddProblem(api.ProblemNoAudioTrack, "the file has no audio track")
		return
	}
	var tagged []release.Language
	for _, t := range p.Audio {
		if l, ok := release.LanguageNamed(t.Language); ok {
			tagged = append(tagged, l)
			if slices.Contains(e.Languages, l) {
				r.Notes = append(r.Notes, fmt.Sprintf("%s audio track found", l.Name()))
				return
			}
		}
	}
	wanted := make([]string, len(e.Languages))
	for i, l := range e.Languages {
		wanted[i] = l.Name()
	}
	switch {
	case len(tagged) == 0:
		r.Notes = append(r.Notes, fmt.Sprintf("audio tracks carry no language tag; %s could not be confirmed", strings.Join(wanted, " or ")))
	case e.Strict:
		r.AddProblem(api.ProblemAudioLanguage, fmt.Sprintf("the file's audio is %s, with no %s track", strings.Join(r.Audio, ", "), strings.Join(wanted, " or ")))
	default:
		r.Notes = append(r.Notes, fmt.Sprintf("no %s audio track; kept because the release was chosen by hand", strings.Join(wanted, " or ")))
	}
}

// Unreadable is the check of a file FFprobe could not read: err, from
// Probe, is its one problem.
func Unreadable(err error) api.FileCheck {
	r := api.FileCheck{Audio: []string{}, Subtitles: []string{}}
	r.AddProblem(api.ProblemUnreadable, err.Error())
	return r
}

// languages names each track's language, or "unknown" without a usable tag.
func languages(tracks []Track) []string {
	out := []string{}
	for _, t := range tracks {
		name := "unknown"
		if l, ok := release.LanguageNamed(t.Language); ok {
			name = l.Name()
		}
		out = append(out, name)
	}
	return out
}
