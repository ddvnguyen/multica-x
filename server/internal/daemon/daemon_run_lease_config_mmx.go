package daemon

import "time"

// DefaultRunLeaseSlice is the soft time slice a run gets before the
// harness issues a time-up notice and asks it to extend or finish.
const DefaultRunLeaseSlice = 30 * time.Minute

// DefaultRunLeaseGrace is how long a run has to answer the time-up notice
// with `multica task extend` before the harness stops it.
const DefaultRunLeaseGrace = 2 * time.Minute
