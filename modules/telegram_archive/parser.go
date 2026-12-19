package telegramarchive

import (
	"regexp"
	"strings"
)

var (
	moviePrefix  = regexp.MustCompile(`(?i)^(فیلم|movie)\s*[:：-]\s*`)
	seriesPrefix = regexp.MustCompile(`(?i)^(سریال|series)\s*[:：-]\s*`)
	episodeRegex = regexp.MustCompile(`(?i)(قسمت|اپیزود|episode|ep)\s*[\d۰-۹]+`)
	yearRegex    = regexp.MustCompile(`\b(19|20)\d{2}\b`)
)

func ParseTitleAndKind(text string) (string, string) {
	text = strings.TrimSpace(text)

	kind := "movie"

	if seriesPrefix.MatchString(text) {
		kind = "series"
		text = seriesPrefix.ReplaceAllString(text, "")
	} else if moviePrefix.MatchString(text) {
		text = moviePrefix.ReplaceAllString(text, "")
	} else if episodeRegex.MatchString(text) {
		kind = "series"
	}

	text = episodeRegex.ReplaceAllString(text, "")
	text = yearRegex.ReplaceAllString(text, "")
	text = strings.Trim(text, " -_|،,.:؛")

	if text == "" {
		text = "بدون عنوان"
	}

	return strings.TrimSpace(text), kind
}