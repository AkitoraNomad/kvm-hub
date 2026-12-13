package main

// Compare two independent ways of estimating the source cadence, using
// first/last samples of a single run. Neither measures display refresh.
type cadence struct {
	Samples, RepeatedSeq, BackwardSeq, BadTimestamps     int
	DriverSeconds, DequeueSeconds, DriverFPS, DequeueFPS float64
	firstDriver, firstDequeued                           int64
	lastDriver                                           int64
	lastSeq                                              uint32
}

func (c *cadence) add(seq uint32, driverNS, dequeuedNS int64) {
	if c.Samples == 0 {
		c.firstDriver, c.firstDequeued = driverNS, dequeuedNS
	} else {
		delta := seq - c.lastSeq
		if delta == 0 {
			c.RepeatedSeq++
		}
		if delta >= 1<<31 {
			c.BackwardSeq++
		}
		if driverNS <= c.lastDriver {
			c.BadTimestamps++
		}
	}
	c.lastDriver, c.lastSeq = driverNS, seq
	c.Samples++
	c.DriverSeconds = float64(driverNS-c.firstDriver) / 1e9
	c.DequeueSeconds = float64(dequeuedNS-c.firstDequeued) / 1e9
	if c.DequeueSeconds > 0 {
		c.DequeueFPS = float64(c.Samples-1) / c.DequeueSeconds
	}
	if c.BadTimestamps == 0 && c.DriverSeconds > 0 {
		c.DriverFPS = float64(c.Samples-1) / c.DriverSeconds
	} else {
		c.DriverFPS = 0
	}
}
