package flow

// AdvisorIndexBuilds is how many advisor indexes have been built so far, so a test can count the builds of one
// render.
func AdvisorIndexBuilds() int64 { return advisorIndexBuilds.Load() }
