package api

import (
	"errors"
	"maps"
	"time"
)

// SystemUpdate defines a struct to hold information about the system's update policy.
//
// swagger:model
type SystemUpdate struct {
	Config SystemUpdateConfig `json:"config" yaml:"config"`

	State SystemUpdateState `incusos:"-" json:"state" yaml:"state"`
}

// SystemUpdateConfig defines a struct to hold configuration details for the update checks.
type SystemUpdateConfig struct {
	AutoReboot         bool                            `json:"auto_reboot"                   yaml:"auto_reboot"`
	Channel            string                          `json:"channel"                       yaml:"channel"`
	CheckFrequency     string                          `json:"check_frequency"               yaml:"check_frequency"`
	MaintenanceWindows []SystemUpdateMaintenanceWindow `json:"maintenance_windows,omitempty" yaml:"maintenance_windows,omitempty"`
	SkipStartupCheck   bool                            `json:"skip_startup_check,omitempty"  yaml:"skip_startup_check,omitempty"`
}

// SystemUpdateStatus is the update status of the OS or of an application.
type SystemUpdateStatus string

const (
	// SystemUpdateStatusUpToDate indicates that the latest available version is in use.
	SystemUpdateStatusUpToDate SystemUpdateStatus = "up_to_date"

	// SystemUpdateStatusUpdatePending indicates that a newer version is available but not installed yet.
	SystemUpdateStatusUpdatePending SystemUpdateStatus = "update_pending"

	// SystemUpdateStatusNeedsReboot indicates that a newer version is installed and takes effect on reboot.
	SystemUpdateStatusNeedsReboot SystemUpdateStatus = "needs_reboot"
)

// SystemUpdateState holds information about the current update state.
type SystemUpdateState struct {
	LastCheck   time.Time `json:"last_check"   yaml:"last_check"` // In system's timezone.
	Status      string    `json:"status"       yaml:"status"`
	NeedsReboot bool      `json:"needs_reboot" yaml:"needs_reboot"`
	InProgress  bool      `json:"in_progress"  yaml:"in_progress"`

	OSStatus          SystemUpdateStatus            `json:"os_status,omitempty"          yaml:"os_status,omitempty"`          // Empty until the first check since boot.
	ApplicationStatus map[string]SystemUpdateStatus `json:"application_status,omitempty" yaml:"application_status,omitempty"` // Empty until the first check since boot.

	PendingMaintenanceWindowCheck bool `json:"-"`
}

// SetApplicationStatus records the update status of an application.
func (s *SystemUpdateState) SetApplicationStatus(name string, status SystemUpdateStatus) {
	// Replace the map so that concurrent readers never see it change.
	statuses := maps.Clone(s.ApplicationStatus)
	if statuses == nil {
		statuses = map[string]SystemUpdateStatus{}
	}

	statuses[name] = status
	s.ApplicationStatus = statuses
}

// KeepApplicationStatus drops the update status of all but the listed applications.
func (s *SystemUpdateState) KeepApplicationStatus(names []string) {
	statuses := map[string]SystemUpdateStatus{}

	for _, name := range names {
		status, ok := s.ApplicationStatus[name]
		if ok {
			statuses[name] = status
		}
	}

	s.ApplicationStatus = statuses
}

// SystemUpdateMaintenanceWindow defines a maintenance window for when it is acceptable to check for and apply updates.
// StartDayOfWeek and EndDayOfWeek are optional, and if non-zero can be used to limit the migration window to certain day(s).
type SystemUpdateMaintenanceWindow struct {
	StartDayOfWeek Weekday `json:"start_day_of_week,omitempty" yaml:"start_day_of_week,omitempty"`
	StartHour      int     `json:"start_hour"                  yaml:"start_hour"`
	StartMinute    int     `json:"start_minute"                yaml:"start_minute"`
	EndDayOfWeek   Weekday `json:"end_day_of_week,omitempty"   yaml:"end_day_of_week,omitempty"`
	EndHour        int     `json:"end_hour"                    yaml:"end_hour"`
	EndMinute      int     `json:"end_minute"                  yaml:"end_minute"`
}

// Validate performs basic sanity checks against update configuration.
func (c *SystemUpdateConfig) Validate() error {
	// Check the update frequency is valid.
	if c.CheckFrequency != "never" {
		frequency, err := time.ParseDuration(c.CheckFrequency)
		if err != nil {
			return errors.New("invalid update check frequency: " + err.Error())
		}

		if frequency < 0 {
			return errors.New("invalid update check frequency: must be a positive value")
		}
	}

	// Basic maintenance window validation.
	for _, mw := range c.MaintenanceWindows {
		// To simplify logic, we don't allow a week-long migration window
		// to start and end on the same day.
		if mw.StartDayOfWeek != NONE && mw.StartDayOfWeek == mw.EndDayOfWeek {
			if mw.EndHour*60+mw.EndMinute < mw.StartHour*60+mw.StartMinute {
				return errors.New("invalid migration window: end time is before start time")
			}
		}

		// If either StartDayOfWeek or EndDayOfWeek is specified, the other must be too.
		if (mw.StartDayOfWeek == NONE && mw.EndDayOfWeek != NONE) || (mw.StartDayOfWeek != NONE && mw.EndDayOfWeek == NONE) {
			return errors.New("invalid migration window: both StartDayOfWeek and EndDayOfWeek must be provided")
		}
	}

	return nil
}

// IsCurrentlyActive returns true if the maintenance window is active.
func (w *SystemUpdateMaintenanceWindow) IsCurrentlyActive() bool {
	return w.IsActive(time.Now())
}

// IsActive returns true if the maintenance window will be active at the given point in time.
func (w *SystemUpdateMaintenanceWindow) IsActive(t time.Time) bool {
	return w.TimeUntilActiveReference(t) == 0*time.Minute
}

// TimeUntilActive returns a time.Duration representing the amount of time until the maintenance window becomes active.
func (w *SystemUpdateMaintenanceWindow) TimeUntilActive() time.Duration {
	return w.TimeUntilActiveReference(time.Now())
}

// TimeUntilActiveReference returns a time.Duration representing the amount of time until the maintenance window becomes
// active compared to the given reference time.
func (w *SystemUpdateMaintenanceWindow) TimeUntilActiveReference(t time.Time) time.Duration {
	// Compute maintenance windows as the number of minutes since 00:00 on Sunday.
	// We don't care about actual dates, just (potentially) days of the week and
	// a start/end time for each window.
	startOffset := 0
	endOffset := 0

	if w.StartDayOfWeek == NONE && w.EndDayOfWeek == NONE { //nolint:gocritic,nestif
		// If no start day and end day are provided, the maintenance window should trigger
		// each day, so compute the offset based on the current day of week we've been given.
		startOffset += int(t.Weekday()) * 24 * 60
		endOffset += int(t.Weekday()) * 24 * 60

		// Handle a maintenance window that extends beyond one day.
		if w.EndHour*60+w.EndMinute < w.StartHour*60+w.StartMinute {
			if t.Hour()*60+t.Minute() < w.StartHour*60+w.StartMinute {
				startOffset -= 24 * 60
			} else {
				endOffset += 24 * 60
			}
		}
	} else if w.StartDayOfWeek == w.EndDayOfWeek {
		// Just a single day.
		startOffset += int(w.StartDayOfWeek.ToWeekday()) * 24 * 60
		endOffset += int(w.StartDayOfWeek.ToWeekday()) * 24 * 60
	} else {
		if w.StartDayOfWeek.ToWeekday() < w.EndDayOfWeek.ToWeekday() {
			startOffset += int(w.StartDayOfWeek.ToWeekday()) * 24 * 60
			endOffset += int(w.EndDayOfWeek.ToWeekday()) * 24 * 60
		} else {
			startOffset += int(w.StartDayOfWeek.ToWeekday()) * 24 * 60
			endOffset += (int(w.EndDayOfWeek.ToWeekday()) + 7) * 24 * 60
		}
	}

	// Add the specific hour and minute values to the start and end.
	startOffset += w.StartHour*60 + w.StartMinute
	endOffset += w.EndHour*60 + w.EndMinute

	// Compute our current offset for comparison with the start and end.
	currentPosition := int(t.Weekday())*24*60 + t.Hour()*60 + t.Minute()
	if endOffset >= 7*24*60 && int(t.Weekday()) <= int(w.EndDayOfWeek.ToWeekday()) {
		currentPosition += 7 * 24 * 60
	}

	// Migration window is currently active.
	if startOffset <= currentPosition && currentPosition <= endOffset {
		return 0 * time.Minute
	}

	// Migration window hasn't yet started.
	if currentPosition < startOffset {
		return time.Duration(startOffset-currentPosition) * time.Minute
	}

	// Migration window has finished, and repeats each day.
	if w.StartDayOfWeek == NONE && w.EndDayOfWeek == NONE {
		return time.Duration(startOffset-currentPosition)*time.Minute + 24*time.Hour
	}

	dayDiff := int(w.EndDayOfWeek.ToWeekday()) - int(w.StartDayOfWeek.ToWeekday())

	// Migration window has finished, and end day doesn't wrap around the end of a week.
	if dayDiff > 0 {
		return time.Duration(startOffset-currentPosition)*time.Minute + time.Duration(7*24)*time.Hour
	}

	// Migration window has finished, and end day does wrap around the end of a week.
	return time.Duration(startOffset-currentPosition)*time.Minute + time.Duration(dayDiff+7)*24*time.Hour
}
