package rest

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
	"github.com/lxc/incus-os/incus-osd/internal/scheduling"
	"github.com/lxc/incus-os/incus-osd/internal/update"
)

// swagger:operation GET /1.0/system/update system system_get_update
//
//	Get update information
//
//	Returns the current system update state and configuration information.
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    description: State and configuration for the system update
//	    schema:
//	      type: object
//	      description: Sync response
//	      properties:
//	        type:
//	          description: Response type
//	          example: sync
//	          type: string
//	        status:
//	          type: string
//	          description: Status description
//	          example: Success
//	        status_code:
//	          type: integer
//	          description: Status code
//	          example: 200
//	        metadata:
//	          $ref: "#/definitions/SystemUpdate"

// swagger:operation PUT /1.0/system/update system system_put_update
//
//	Update system update configuration
//
//	Updates the system update configuration.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: Update configuration
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemUpdate"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
func (s *Server) apiSystemUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Return the current system update state.
		_ = response.SyncResponse(true, s.state.System.Update).Render(w)
	case http.MethodPut:
		// Apply a new system update configuration.
		newConfig := &api.SystemUpdate{}

		// Update the system update configuration from request's body.
		err := json.NewDecoder(r.Body).Decode(newConfig)
		if err != nil {
			_ = response.BadRequest(err).Render(w)

			return
		}

		// Ensure the new configuration is valid.
		err = newConfig.Config.Validate()
		if err != nil {
			_ = response.BadRequest(err).Render(w)

			return
		}

		// Set the new update check frequency.
		if newConfig.Config.CheckFrequency != s.state.System.Update.Config.CheckFrequency { //nolint:nestif
			if newConfig.Config.CheckFrequency != "never" {
				err := s.jobScheduler.RegisterJob(scheduling.JobName(update.UpdateCheckJob), newConfig.Config.CheckFrequency, update.CheckRespectMaintenanceWindows, s.state)
				if err != nil {
					if errors.Is(err, scheduling.ErrInvalidSchedule) {
						_ = response.BadRequest(errors.New("invalid expression provided for update schedule")).Render(w)

						return
					}

					_ = response.InternalError(err).Render(w)

					return
				}
			} else {
				err := s.jobScheduler.RemoveJob(scheduling.JobName(update.UpdateCheckJob))
				if err != nil {
					_ = response.BadRequest(err).Render(w)

					return
				}
			}
		}

		// Apply the updated configuration.
		s.state.System.Update.Config = newConfig.Config

		_ = response.EmptySyncResponse.Render(w)

		_ = s.state.Save()
	default:
		// If none of the supported methods, return NotImplemented.
		_ = response.NotImplemented(nil).Render(w)
	}
}

// swagger:operation POST /1.0/system/update/:check system system_post_update_check
//
//	Trigger update check
//
//	Triggers an immediate system update check.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: options
//	    description: Optional update check options, os_only only checks for OS updates and skip_secure_boot skips Secure Boot key updates
//	    required: false
//	    schema:
//	      type: object
//	      example: {"os_only": false, "skip_secure_boot": true}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
func (s *Server) apiSystemUpdateCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type checkPost struct {
		OSOnly         bool `json:"os_only"`
		SkipSecureBoot bool `json:"skip_secure_boot"`
	}

	check := &checkPost{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(check)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	// Pick the type of update check, an OS-only one never includes Secure Boot key updates.
	trigger := s.state.TriggerUpdate
	if check.OSOnly {
		trigger = s.state.TriggerOSOnlyUpdate
	} else if check.SkipSecureBoot {
		trigger = s.state.TriggerNoSecureBootUpdate
	}

	// Non-blocking send so the request returns immediately even if a check is already pending.
	select {
	case trigger <- true:
	default:
	}

	_ = response.EmptySyncResponse.Render(w)
}
