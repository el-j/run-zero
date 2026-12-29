package cachehealth

import (
	"errors"
	"regexp"
	"strconv"
)

var (
	errAptReport = errors.New("unrecognised apt-cacher-ng report")
	fetchedRow   = regexp.MustCompile(`(?s)Data fetched:(.*?)</tr>`)
	servedRow    = regexp.MustCompile(`(?s)Data served:(.*?)</tr>`)
	sizeCell     = regexp.MustCompile(`([0-9][0-9.]*)\s*([KMGT]?)(?:i?B|bytes?)\s*</td>`)
)

var unitFactor = map[string]float64{"": 1, "K": 1 << 10, "M": 1 << 20, "G": 1 << 30, "T": 1 << 40}

// firstSize returns the first byte count in an apt-cacher-ng report row, which
// is the "since startup" column.
func firstSize(row *regexp.Regexp, page string) (float64, bool) {
	rm := row.FindStringSubmatch(page)
	if rm == nil {
		return 0, false
	}
	m := sizeCell.FindStringSubmatch(rm[1])
	if m == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, false
	}
	return n * unitFactor[m[2]], true
}

// AptHitRate derives the byte hit rate since startup from the plain
// /acng-report.html page: 1 - fetched-from-internet / served-to-clients. It
// does not trigger a log count. It fails when the page is not recognisable or
// nothing was served yet.
func AptHitRate(page string) (float64, error) {
	fetched, okF := firstSize(fetchedRow, page)
	served, okS := firstSize(servedRow, page)
	if !okF || !okS || served <= 0 || fetched > served {
		return 0, errAptReport
	}
	return 100 * (1 - fetched/served), nil
}
