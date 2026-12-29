package cachehealth

import (
	"errors"
	"regexp"
	"strconv"
	"strings"
)

var (
	errAptReport = errors.New("unrecognised apt-cacher-ng report")
	fetchedCell  = regexp.MustCompile(`(?s)Data fetched:\s*</td>\s*<td[^>]*>(.*?)</td>`)
	servedCell   = regexp.MustCompile(`(?s)Data served:\s*</td>\s*<td[^>]*>(.*?)</td>`)
	htmlTag      = regexp.MustCompile(`(?s)<[^>]*>`)
	sizeText     = regexp.MustCompile(`^([0-9]{1,3}(?:,[0-9]{3})+|[0-9]+)(\.[0-9]+)?\s*(?:([KMGT])i?B|bytes?|B)$`)
)

var unitFactor = map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}

// firstSize returns the byte count in the first cell after the row label, the
// "since startup" column. The cell must hold exactly one size and nothing else.
func firstSize(cell *regexp.Regexp, page string) (float64, bool) {
	cm := cell.FindStringSubmatch(page)
	if cm == nil {
		return 0, false
	}
	m := sizeText.FindStringSubmatch(strings.TrimSpace(htmlTag.ReplaceAllString(cm[1], "")))
	if m == nil {
		return 0, false
	}
	// The pattern admits only digits, group commas and one fraction.
	n, _ := strconv.ParseFloat(strings.ReplaceAll(m[1], ",", "")+m[2], 64)
	return n * unitFactor[m[3]], true
}

// AptHitRate derives the byte hit rate since startup from the plain
// /acng-report.html page: 1 - fetched-from-internet / served-to-clients. It
// does not trigger a log count. It fails when the page is not recognisable or
// nothing was served yet.
func AptHitRate(page string) (float64, error) {
	fetched, okF := firstSize(fetchedCell, page)
	served, okS := firstSize(servedCell, page)
	if !okF || !okS || served <= 0 || fetched > served {
		return 0, errAptReport
	}
	return 100 * (1 - fetched/served), nil
}
