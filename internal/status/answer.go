package status

import "time"

// Answer is what a workflow run was told about where its jobs run.
type Answer struct {
	URL  string // of the workflow run
	At   time.Time
	Jobs []Sent
}

// Sent are the jobs with one name of the workflow's choice that were sent to one place. The parts of a matrix can go to several.
type Sent struct {
	Name  string `json:"name"` // as the workflow calls it when it asks; GitHub's name of the job can be another one
	Kind  string `json:"kind"`
	Place string `json:"place"`
	Fleet bool   `json:"fleet,omitempty"` // the place is a profile
	Label string `json:"label"`
	Jobs  int    `json:"jobs"`
}

// AnswersFor is how long an answer is remembered: the jobs of the last 24 hours can belong to a run that asked some hours before.
const AnswersFor = Remembered + 6*time.Hour
