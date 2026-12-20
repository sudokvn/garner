package release

import "strings"

func (p *parser) nextWord(i int, word string) bool {
	return i+1 < len(p.toks) && !p.used[i+1] && strings.EqualFold(p.toks[i+1].text, word)
}

// formatTags marks tags whose meaning depends on their position. Read
// them before episode titles and language runs can absorb them as words.
func (p *parser) formatTags() {
	resolution := false
	for i := p.titleEnd; i < len(p.toks); i++ {
		if p.used[i] {
			continue
		}
		t := &p.toks[i]
		if t.kind == kResolution {
			resolution = true
		}
		switch strings.ToLower(t.text) {
		case "iso", "bdmv", "bd25", "bd50", "bd66", "bd100":
			t.kind, t.flag = kFlag, FullDisc
		case "complete":
			j := i
			if p.nextWord(j, "uhd") {
				j++
			}
			if p.nextWord(j, "bluray") || p.nextWord(j, "blu-ray") {
				p.toks[j+1].flag = FullDisc
			}
		case "upscaled", "upscale", "uprez", "ups", "upsuhd", "regraded", "aius", "theupscaler":
			if resolution {
				t.kind, t.flag = kFlag, Upscaled
			}
		case "ai":
			if resolution && (p.nextWord(i, "enhanced") || p.nextWord(i, "remastered")) {
				t.kind, t.flag = kFlag, Upscaled
				t.end = p.toks[i+1].end
				p.used[i+1] = true
			}
		}
	}
}

// FullBluRay reports a disc image or an untouched Blu-ray with a disc
// codec. German DL and ML encodes often name AVC or HEVC instead of the
// encoder. Only an explicit disc tag counts in that case.
func (c Claims) FullBluRay() bool {
	var remux, bluray, codec, german, multi bool
	for _, f := range c.Flags {
		switch f.Value {
		case FullDisc:
			return true
		case Remux:
			remux = true
		}
	}
	for _, s := range c.Source {
		switch strings.ToLower(c.Name[s.Span.Start:s.Span.End]) {
		case "bluray", "blu-ray", "bd":
			bluray = true
		case "bdrip", "brrip":
			return false
		}
	}
	if !bluray || remux {
		return false
	}
	for _, v := range c.Video {
		switch v.Value {
		case "x264", "x265", "x.264", "x.265":
			return false
		case "avc", "hevc", "vc-1", "vc1", "mpeg-2", "mpeg2":
			codec = true
		}
	}
	for _, a := range c.Audio {
		german = german || a.Value == "de"
		multi = multi || a.Value == Original
	}
	for _, m := range c.Markers {
		multi = multi || strings.EqualFold(c.Name[m.Span.Start:m.Span.End], "ml")
	}
	return codec && !(german && multi)
}
