package digest

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// Summary is the structured result the app renders: what needs you, then each
// chat's events in time order. Parts of a long transcript are merged in code,
// not by another LLM call, so length costs no extra requests.
type Summary struct {
	Needs []Item    `json:"needs"`
	Chats []Section `json:"chats"`
}

type Section struct {
	Chat  string `json:"chat"`
	Items []Item `json:"items"`
}

type Item struct {
	At   time.Time `json:"at"`             // zero if the model gave no time
	Chat string    `json:"chat,omitempty"` // only on Needs items
	Who  string    `json:"who,omitempty"`
	Text string    `json:"text"`
}

var (
	headingRe = regexp.MustCompile(`^#{1,4}\s+(.+?)\s*$`)
	// - [Chat] Wed 16 Dec 14:05 Asha: text   (chat, weekday, date, time and who all optional)
	itemRe = regexp.MustCompile(`^\s*(?:[-*•]|\d+\.)\s+(?:\[([^\]]+)\]\s*)?` +
		`(?:(?:[A-Za-z]{3},?\s+)?(\d{1,2}\s+[A-Za-z]{3,9})\.?,?\s+)?(?:(\d{1,2}:\d{2})\s*)?` +
		`(?:[—–-]\s*)?(?:([^:\[\]]{1,28}?):\s+)?(.+?)\s*$`)
	// A "Needs you" line whose chat name lost its brackets: "- Hackathon core 17:04 Asha: text".
	bareRe = regexp.MustCompile(`^\s*(?:[-*•]|\d+\.)\s+([^\[\]]+?)\s+(?:\d{1,2}\s+[A-Za-z]{3,9}\s+)?(\d{1,2}:\d{2})\s+` +
		`(?:([^:]{1,28}?):\s+)?(.+?)\s*$`)
)

// parseSummary reads the line format the prompt asks for. Anything else the
// model writes (preamble, blank lines) is ignored rather than shown.
func parseSummary(text string, now time.Time) Summary {
	var s Summary
	var cur *Section
	inNeeds := false
	day := now // carried forward when a line gives a time but no date
	for _, line := range strings.Split(text, "\n") {
		line = strings.ReplaceAll(strings.TrimSpace(line), "**", "")
		if line == "" {
			continue
		}
		if m := headingRe.FindStringSubmatch(line); m != nil {
			name := strings.TrimSpace(m[1])
			inNeeds = strings.Contains(strings.ToLower(name), "needs you")
			if !inNeeds {
				s.Chats = append(s.Chats, Section{Chat: name})
				cur = &s.Chats[len(s.Chats)-1]
			}
			continue
		}
		m := itemRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		if inNeeds && m[1] == "" && m[3] == "" {
			if b := bareRe.FindStringSubmatch(line); b != nil {
				m = []string{line, b[1], "", b[2], b[3], b[4]}
			}
		}
		it := Item{Chat: strings.TrimSpace(m[1]), Who: strings.TrimSpace(m[4]), Text: strings.TrimSpace(m[5])}
		if m[2] != "" {
			if d, err := time.ParseInLocation("2 Jan 2006", m[2][:min(len(m[2]), 6)]+" "+now.Format("2006"), now.Location()); err == nil {
				if d.After(now.Add(48 * time.Hour)) { // "28 Dec" read in early January
					d = d.AddDate(-1, 0, 0)
				}
				day = d
			}
		}
		if m[3] != "" {
			if t, err := time.Parse("15:04", m[3]); err == nil {
				it.At = time.Date(day.Year(), day.Month(), day.Day(), t.Hour(), t.Minute(), 0, 0, now.Location())
			}
		}
		if it.Text == "" {
			continue
		}
		switch {
		case inNeeds:
			s.Needs = append(s.Needs, it)
		case cur != nil:
			it.Chat = ""
			cur.Items = append(cur.Items, it)
		}
	}
	// Drop chats the model listed with nothing under them.
	out := s.Chats[:0]
	for _, c := range s.Chats {
		if len(c.Items) > 0 {
			out = append(out, c)
		}
	}
	s.Chats = out
	return s
}

// resolveDates replaces the model's dates with the real ones: the model only
// has to copy HH:MM, and the transcript knows which day each message was sent.
// Within a chat, items are in order, so each takes the first matching message
// at or after the previous item. Needs items take the latest match.
func (s *Summary) resolveDates(times map[string][]time.Time) {
	pick := func(chat string, at, after time.Time, latest bool) time.Time {
		if at.IsZero() {
			return at
		}
		c := times[chat+"|"+at.Format("15:04")]
		if len(c) == 0 {
			return at
		}
		if latest {
			return c[len(c)-1]
		}
		for _, t := range c {
			if !t.Before(after) {
				return t
			}
		}
		return c[len(c)-1]
	}
	for i := range s.Needs {
		s.Needs[i].At = pick(s.Needs[i].Chat, s.Needs[i].At, time.Time{}, true)
	}
	for ci := range s.Chats {
		var prev time.Time
		for ii := range s.Chats[ci].Items {
			it := &s.Chats[ci].Items[ii]
			it.At = pick(s.Chats[ci].Chat, it.At, prev, false)
			if !it.At.IsZero() {
				prev = it.At
			}
		}
	}
}

// merge appends another part's summary: same-named chats join, duplicate
// "needs you" lines (a chat split across parts) collapse.
func (s *Summary) merge(o Summary) {
	seen := map[string]bool{}
	for _, n := range s.Needs {
		seen[strings.ToLower(n.Text)] = true
	}
	for _, n := range o.Needs {
		if !seen[strings.ToLower(n.Text)] {
			s.Needs = append(s.Needs, n)
			seen[strings.ToLower(n.Text)] = true
		}
	}
	idx := map[string]int{}
	for i, c := range s.Chats {
		idx[c.Chat] = i
	}
	for _, c := range o.Chats {
		if i, ok := idx[c.Chat]; ok {
			s.Chats[i].Items = append(s.Chats[i].Items, c.Items...)
		} else {
			idx[c.Chat] = len(s.Chats)
			s.Chats = append(s.Chats, c)
		}
	}
}

// sorted returns a copy in reading order: needs and each chat's items by
// time, chats by when their first event happened.
func (s Summary) sorted() Summary {
	byTime := func(items []Item) []Item {
		out := append([]Item(nil), items...)
		sort.SliceStable(out, func(i, j int) bool {
			return !out[i].At.IsZero() && (out[j].At.IsZero() || out[i].At.Before(out[j].At))
		})
		return out
	}
	r := Summary{Needs: byTime(s.Needs), Chats: make([]Section, len(s.Chats))}
	for i, c := range s.Chats {
		r.Chats[i] = Section{Chat: c.Chat, Items: byTime(c.Items)}
	}
	sort.SliceStable(r.Chats, func(i, j int) bool {
		a, b := r.Chats[i].Items[0].At, r.Chats[j].Items[0].At
		return !a.IsZero() && (b.IsZero() || a.Before(b))
	})
	return r
}

func (s Summary) empty() bool { return len(s.Needs) == 0 && len(s.Chats) == 0 }

// Markdown renders the summary as text, for the brief's input, the CLI and
// questions about large ranges. maxChars > 0 keeps each chat's newest items
// and drops older ones until it fits.
func (s Summary) Markdown(maxChars int) string {
	render := func(keep int) string {
		var b strings.Builder
		line := func(it Item) {
			b.WriteString("- ")
			if it.Chat != "" {
				b.WriteString("[" + it.Chat + "] ")
			}
			if !it.At.IsZero() {
				b.WriteString(it.At.Format("02 Jan 15:04") + " ")
			}
			if it.Who != "" {
				b.WriteString(it.Who + ": ")
			}
			b.WriteString(it.Text + "\n")
		}
		if len(s.Needs) > 0 {
			b.WriteString("## Needs you\n")
			for _, it := range s.Needs {
				line(it)
			}
		}
		for _, c := range s.Chats {
			b.WriteString("\n## " + c.Chat + "\n")
			items := c.Items
			if keep > 0 && len(items) > keep {
				items = items[len(items)-keep:]
			}
			for _, it := range items {
				line(it)
			}
		}
		return b.String()
	}
	out := render(0)
	for keep := 16; maxChars > 0 && len(out) > maxChars && keep >= 1; keep /= 2 {
		out = render(keep)
	}
	return out
}
