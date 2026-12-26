package simulate

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"
)

// ReadJobs reads a CSV file with the columns queued (RFC 3339) and seconds. The lines may be in any order.
func ReadJobs(r io.Reader) ([]Job, error) {
	rows, err := csv.NewReader(r).ReadAll()
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !slices.Equal(rows[0], []string{"queued", "seconds"}) {
		return nil, errors.New("the first line must be: queued,seconds")
	}
	var jobs []Job
	for i, row := range rows[1:] {
		queued, err := time.Parse(time.RFC3339, row[0])
		if err != nil {
			return nil, fmt.Errorf("line %d: %w", i+2, err)
		}
		seconds, err := strconv.ParseFloat(row[1], 64)
		if err != nil || !(seconds >= 0 && seconds < 1e7) {
			return nil, fmt.Errorf("line %d: %q is not a number of seconds", i+2, row[1])
		}
		jobs = append(jobs, Job{Queued: queued, Duration: time.Duration(seconds * float64(time.Second))})
	}
	slices.SortStableFunc(jobs, func(a, b Job) int { return a.Queued.Compare(b.Queued) })
	return jobs, nil
}
