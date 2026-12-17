package main

import (
	"encoding/json"
	"fmt"
	"os"
)

// acceptedList is conformance/accepted-drift.json: findings that are known,
// each held by the issue that will fix it. A finding on the list does not
// fail the watch, and -update keeps m80's value for it in the inventory. The
// issue that fixes a finding deletes its block and runs -update.
type acceptedList struct {
	About  []string        `json:"about"`
	Issues []acceptedIssue `json:"issues"`
}

type acceptedIssue struct {
	Issue    int      `json:"issue"`
	Title    string   `json:"title"`
	Findings []string `json:"findings"`
}

// loadAccepted reads the list and indexes it by finding line. A missing file
// is an empty list. A line listed twice is an error: two issues cannot both
// own one finding.
func loadAccepted(path string) (acceptedList, map[string]int, error) {
	var l acceptedList
	byLine := map[string]int{}
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return l, byLine, nil
	}
	if err != nil {
		return l, nil, err
	}
	if err := json.Unmarshal(raw, &l); err != nil {
		return l, nil, err
	}
	for _, is := range l.Issues {
		if is.Issue <= 0 {
			return l, nil, fmt.Errorf("an entry has no issue number")
		}
		for _, f := range is.Findings {
			if prev, dup := byLine[f]; dup {
				return l, nil, fmt.Errorf("%q is listed under #%d and #%d", f, prev, is.Issue)
			}
			byLine[f] = is.Issue
		}
	}
	return l, byLine, nil
}
