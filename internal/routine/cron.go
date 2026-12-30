package routine

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// CronSchedule is a parsed 5-field cron expression.
type CronSchedule struct {
	minute, hour, dom, month, dow map[int]bool
	domRestricted, dowRestricted  bool
}

// ParseCron parses standard 5-field cron ("m h dom mon dow") plus macros
// @hourly/@daily/@weekly/@monthly/@yearly.
func ParseCron(expr string) (*CronSchedule, error) {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return nil, fmt.Errorf("cron expression is required")
	}
	switch strings.ToLower(expr) {
	case "@hourly":
		expr = "0 * * * *"
	case "@daily", "@midnight":
		expr = "0 0 * * *"
	case "@weekly":
		expr = "0 0 * * 0"
	case "@monthly":
		expr = "0 0 1 * *"
	case "@yearly", "@annually":
		expr = "0 0 1 1 *"
	}
	fields := strings.Fields(expr)
	if len(fields) != 5 {
		return nil, fmt.Errorf("cron must have 5 fields (minute hour day month weekday), got %d", len(fields))
	}
	c := &CronSchedule{}
	var err error
	if c.minute, err = parseField(fields[0], 0, 59); err != nil {
		return nil, fmt.Errorf("cron minute: %w", err)
	}
	if c.hour, err = parseField(fields[1], 0, 23); err != nil {
		return nil, fmt.Errorf("cron hour: %w", err)
	}
	if c.dom, err = parseField(fields[2], 1, 31); err != nil {
		return nil, fmt.Errorf("cron day: %w", err)
	}
	if c.month, err = parseField(fields[3], 1, 12); err != nil {
		return nil, fmt.Errorf("cron month: %w", err)
	}
	if c.dow, err = parseField(fields[4], 0, 7); err != nil {
		return nil, fmt.Errorf("cron weekday: %w", err)
	}
	if c.dow[7] {
		c.dow[0] = true
	}
	c.domRestricted = !isWildcard(fields[2])
	c.dowRestricted = !isWildcard(fields[4])
	return c, nil
}

func isWildcard(f string) bool { return f == "*" || f == "?" }

func parseField(field string, min, max int) (map[int]bool, error) {
	out := map[int]bool{}
	field = strings.TrimSpace(field)
	if field == "" {
		return nil, fmt.Errorf("empty field")
	}
	for _, part := range strings.Split(field, ",") {
		part = strings.TrimSpace(part)
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			n, err := strconv.Atoi(part[i+1:])
			if err != nil || n <= 0 {
				return nil, fmt.Errorf("invalid step %q", part[i+1:])
			}
			step = n
			part = part[:i]
		}
		var lo, hi int
		switch {
		case part == "*" || part == "?":
			lo, hi = min, max
		case strings.Contains(part, "-"):
			ab := strings.SplitN(part, "-", 2)
			a, err1 := strconv.Atoi(ab[0])
			b, err2 := strconv.Atoi(ab[1])
			if err1 != nil || err2 != nil {
				return nil, fmt.Errorf("invalid range %q", part)
			}
			lo, hi = a, b
		default:
			v, err := strconv.Atoi(part)
			if err != nil {
				return nil, fmt.Errorf("invalid value %q", part)
			}
			lo, hi = v, v
		}
		if lo < min || hi > max || lo > hi {
			return nil, fmt.Errorf("value out of range [%d,%d]: %q", min, max, part)
		}
		for v := lo; v <= hi; v += step {
			out[v] = true
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("no values")
	}
	return out, nil
}

// Next returns the first matching time strictly after t.
func (c *CronSchedule) Next(t time.Time) time.Time {
	cur := t.Truncate(time.Minute).Add(time.Minute)
	limit := cur.AddDate(0, 0, 400)
	for cur.Before(limit) {
		if !c.month[int(cur.Month())] {
			cur = time.Date(cur.Year(), cur.Month()+1, 1, 0, 0, 0, 0, cur.Location())
			continue
		}
		domOK := c.dom[cur.Day()]
		dowOK := c.dow[int(cur.Weekday())]
		dayOK := domOK && dowOK
		if c.domRestricted && c.dowRestricted {
			dayOK = domOK || dowOK
		}
		if !dayOK {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day()+1, 0, 0, 0, 0, cur.Location())
			continue
		}
		if !c.hour[cur.Hour()] {
			cur = time.Date(cur.Year(), cur.Month(), cur.Day(), cur.Hour()+1, 0, 0, 0, cur.Location())
			continue
		}
		if !c.minute[cur.Minute()] {
			cur = cur.Add(time.Minute)
			continue
		}
		return cur
	}
	return time.Time{}
}

// NextCron returns the next fire time for expr after t.
func NextCron(expr string, t time.Time) (time.Time, error) {
	c, err := ParseCron(expr)
	if err != nil {
		return time.Time{}, err
	}
	next := c.Next(t)
	if next.IsZero() {
		return time.Time{}, fmt.Errorf("cron %q never fires within 400 days", expr)
	}
	return next, nil
}
