package fleet

import (
	"sort"
	"strings"
	"unicode"

	"github.com/blackcode-ch/tmx-go/internal/peertext"
)

const (
	MaxTopicSuggestions = 3
	maxTopicTypoRunes   = 120
)

type topicSuggestion struct {
	title string
	score int
}

func shortlistTopics(matches []topicSuggestion) []string {
	sort.SliceStable(matches, func(i, j int) bool { return matches[i].score < matches[j].score })
	var titles []string
	seen := make(map[string]bool)
	for _, match := range matches {
		title := peertext.Field(match.title)
		key := strings.ToLower(title)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		titles = append(titles, title)
		if len(titles) == MaxTopicSuggestions {
			break
		}
	}
	return titles
}

func normalizedTopic(title string) string {
	s := strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return ' '
	}, title)
	return strings.Join(strings.Fields(s), " ")
}

// topicSimilarity ranks exact normalized titles, then complete prefixes, then
// small typos. A negative result is too far away to offer as a choice.
func topicSimilarity(query, candidate string) int {
	switch {
	case query == "" || candidate == "":
		return -1
	case query == candidate:
		return 0
	case strings.HasPrefix(query, candidate+" ") || strings.HasPrefix(candidate, query+" "):
		return 1
	}
	a, b := []rune(query), []rune(candidate)
	if len(a) < len(b) {
		a, b = b, a
	}
	limit := 1
	if len(b) >= 8 {
		limit = 2
	}
	if len(b) < 3 || len(a) > maxTopicTypoRunes || len(a)-len(b) > limit {
		return -1
	}
	var first, second [maxTopicTypoRunes + 1]int
	prev, next := first[:], second[:]
	for j := range b {
		prev[j+1] = j + 1
	}
	for i, x := range a {
		next[0] = i + 1
		rowMin := next[0]
		for j, y := range b {
			cost := 0
			if x != y {
				cost = 1
			}
			next[j+1] = min(next[j]+1, prev[j+1]+1, prev[j]+cost)
			rowMin = min(rowMin, next[j+1])
		}
		if rowMin > limit {
			return -1
		}
		prev, next = next, prev
	}
	if distance := prev[len(b)]; distance <= limit {
		return 2 + distance
	}
	return -1
}
