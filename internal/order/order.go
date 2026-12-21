// Package order provides the single newest-first ordering helper used by
// lists and tables that are presented to people.
package order

import (
	"sort"
	"time"
)

// NewestFirst returns a copy of items ordered by at descending. Equal times
// keep their input order, so callers can decide how ties are broken.
func NewestFirst[T any](items []T, at func(T) time.Time) []T {
	out := append([]T(nil), items...)
	sort.SliceStable(out, func(i, j int) bool {
		return at(out[i]).After(at(out[j]))
	})
	return out
}
