package app

import (
	"time"

	"walkie/internal/outbound"
)

// quietAlarmTick is how often the daemon looks.
const quietAlarmTick = time.Minute

// quietAlarmSleep is a gap between two looks long enough to mean the machine slept. The time
// asleep is not counted as quiet, since nobody could have worked or answered then.
const quietAlarmSleep = 5 * time.Minute

// runQuietAlarm looks once a minute for as long as the daemon runs.
func (s *server) runQuietAlarm() {
	ticker := time.NewTicker(quietAlarmTick)
	defer ticker.Stop()
	awake, last := time.Now(), time.Now()
	for {
		select {
		case <-s.quit:
			return
		case now := <-ticker.C:
			if now.Sub(last) > quietAlarmSleep {
				awake = now
			}
			last = now
			// The pushes go out with no lock held, so a slow push server holds up nothing.
			for _, post := range outbound.QuietAlarmCheck(s.dir, &s.orders, now, awake) {
				post()
			}
		}
	}
}
