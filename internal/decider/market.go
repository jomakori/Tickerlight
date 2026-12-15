package decider

import (
	"time"
	// Embedded zone database: the console image is a bare alpine rootfs with no
	// tzdata package, so LoadLocation would panic there.
	_ "time/tzdata"
)

// nyLocation is loaded once; a missing tzdata database is a startup
// error, not a silent UTC fallback, because market hours computed against
// the wrong zone would misfire by hours.
var nyLocation = func() *time.Location {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		panic("decider: load America/New_York: " + err.Error())
	}
	return loc
}()

// nyseHolidays is the full-day NYSE closure calendar keyed by local date, so
// no network call or calendar dependency is needed to know the market is shut.
var nyseHolidays = map[string]bool{
	// 2026
	"2026-01-01": true, // New Year's Day
	"2026-01-19": true, // MLK Day
	"2026-02-16": true, // Washington's Birthday
	"2026-04-03": true, // Good Friday
	"2026-05-25": true, // Memorial Day
	"2026-06-19": true, // Juneteenth
	"2026-07-03": true, // Independence Day (observed)
	"2026-09-07": true, // Labor Day
	"2026-11-26": true, // Thanksgiving
	"2026-12-25": true, // Christmas Day
	// 2027
	"2027-01-01": true, // New Year's Day
	"2027-01-18": true, // MLK Day
	"2027-02-15": true, // Washington's Birthday
	"2027-03-26": true, // Good Friday
	"2027-05-31": true, // Memorial Day
	"2027-06-18": true, // Juneteenth (observed)
	"2027-07-05": true, // Independence Day (observed)
	"2027-09-06": true, // Labor Day
	"2027-11-25": true, // Thanksgiving
	"2027-12-24": true, // Christmas Day (observed)
}

// NYSEClosed reports whether t falls on a full-day NYSE holiday. New Year's
// Day is never observed early, so a Friday December 31 stays a trading day.
func NYSEClosed(t time.Time) bool {
	return nyseHolidays[t.In(nyLocation).Format("2006-01-02")]
}

// MarketOpen reports whether US equities are open at t: Monday-Friday,
// 09:30 (inclusive) to 16:00 (exclusive), America/New_York. It does not
// account for market holidays.
func MarketOpen(t time.Time) bool {
	local := t.In(nyLocation)
	switch local.Weekday() {
	case time.Saturday, time.Sunday:
		return false
	}
	open := time.Date(local.Year(), local.Month(), local.Day(), 9, 30, 0, 0, nyLocation)
	close := time.Date(local.Year(), local.Month(), local.Day(), 16, 0, 0, 0, nyLocation)
	return !local.Before(open) && local.Before(close)
}

// MarketSession reports whether US equities are trading at t: a regular-hours
// weekday that is not a full-day holiday.
func MarketSession(t time.Time) bool {
	return !NYSEClosed(t) && MarketOpen(t)
}
