package rest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/applications"
	"github.com/lxc/incus-os/incus-osd/internal/providers"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
	"github.com/lxc/incus-os/incus-osd/internal/update"
)

// swagger:operation GET /1.0/applications applications applications_get
//
//	Get currently installed applications
//
//	Returns a list of currently installed applications (URLs).
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    description: API endpoints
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
//	          type: array
//	          description: List of applications
//	          items:
//	            type: string
//	          example: ["/1.0/applications/incus"]

// swagger:operation POST /1.0/applications applications applications_post
//
//	Add an application
//
//	Installs a new application on the system.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: application
//	    description: Application to be installed
//	    required: true
//	    schema:
//	      $ref: "#/definitions/ApplicationInstall"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "409":
//	    $ref: "#/responses/Conflict"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplications(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		// Get the list of applications.
		apps, err := applications.GetInstalled(r.Context(), s.state)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		names := make([]string, 0, len(apps))

		for _, app := range apps {
			names = append(names, app.Name())
		}

		slices.Sort(names)

		endpoint, _ := url.JoinPath(getAPIRoot(r), "applications")

		urls := make([]string, 0, len(names))

		for _, application := range names {
			appURL, _ := url.JoinPath(endpoint, url.PathEscape(application))
			urls = append(urls, appURL)
		}

		_ = response.SyncResponse(true, urls).Render(w)

	case http.MethodPost:
		app := &api.ApplicationInstall{}

		counter := &countWrapper{ReadCloser: r.Body}

		err := json.NewDecoder(counter).Decode(app)
		if err != nil && counter.n > 0 {
			_ = response.BadRequest(err).Render(w)

			return
		}

		// Input validation.
		if app.Name == "" {
			_ = response.BadRequest(errors.New("missing application name")).Render(w)

			return
		}

		// Load the application.
		actualApp, err := applications.Load(r.Context(), s.state, app.Name)
		if err != nil {
			_ = response.BadRequest(err).Render(w)

			return
		}

		// Check if the application is already installed.
		if !app.ForceReinstall && actualApp.IsInstalled() {
			_ = response.Conflict(nil).Render(w)

			return
		}

		// Don't allow more than one primary application to be installed.
		apps, err := applications.GetInstalled(r.Context(), s.state)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		// Check if a specific application version has been specified.
		updateCheckVersion := providers.LatestVersion
		if app.ForceVersion != "" {
			updateCheckVersion = app.ForceVersion
		}

		for _, installedApp := range apps {
			if actualApp.IsPrimary() && installedApp.IsPrimary() { //nolint:nestif
				// If the currently installed primary application is some version of incus and the app we're
				// trying to install is a different version of incus, attempt to replace the existing application.
				if strings.HasPrefix(installedApp.Name(), "incus") && strings.HasPrefix(app.Name, "incus") {
					err := installedApp.CanBeReplaced(r.Context(), app.Name)
					if err != nil {
						// If asked to force-reinstall the incus{,-lts-7.0} application, ignore error about replacing itself.
						if app.ForceReinstall && strings.HasSuffix(err.Error(), "with itself") {
							break
						}

						_ = response.BadRequest(err).Render(w)

						return
					}

					// It is possible to replace the currently installed version of incus,
					// so let's attempt to do so.
					slog.InfoContext(r.Context(), "Preparing to replace Incus application '"+installedApp.Name()+"' with '"+app.Name+"'")

					// Perform the replacement of the incus application in its own gofunc. Without doing
					// this, an error occurs when attempting to restart incus.service.
					go func() { //nolint:contextcheck,gosec
						// We must use our own context here, since the request's context will quickly go away.
						ctx := context.Background()

						// Clear the current incus application state. We do manually set its
						// initialized state to true, since we shouldn't try to re-initialize
						// the incus application when installing the different version.
						s.state.Applications.Incus = api.ApplicationIncus{}
						s.state.Applications.Incus.State.Initialized = true

						// Remove the existing sysext image(s).
						err = applications.RemoveExtension(ctx, installedApp)
						if err != nil {
							slog.ErrorContext(ctx, "Failed to remove sysext images for application '"+installedApp.Name()+"'", "error", err)

							return
						}

						// At this point, the prior incus application is gone, although any local data
						// is still preserved. Install the "new" incus application to complete the
						// version switch.
						err = update.CheckApplications(ctx, s.state, []string{app.Name}, updateCheckVersion, true, false)
						if err != nil {
							slog.ErrorContext(ctx, "Failed to install new application '"+app.Name+"'", "error", err)

							return
						}
					}()

					_ = response.EmptySyncResponse.Render(w)

					return
				}

				_ = response.BadRequest(errors.New("a primary application is already installed")).Render(w)

				return
			}
		}

		// Install the application. Use a distinct context, so a network error or other interruption
		// won't result in a partially-installed application.
		err = update.CheckApplications(context.Background(), s.state, []string{app.Name}, updateCheckVersion, true, app.ForceReinstall) //nolint:contextcheck
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		_ = response.EmptySyncResponse.Render(w)

	default:
		_ = response.NotImplemented(nil).Render(w)

		return
	}
}

// swagger:operation GET /1.0/applications/{name} applications applications_get_application
//
//	Get application-specific information
//
//	Returns application-specific state and configuration information.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    description: State and configuration for the application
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
//	          type: object
//	          description: State and configuration for the application
//	          example: {"state":{"is_primary":true,"initialized":true,"friendly_version":"7.0.0 [202511041800]","version":"202511041800","available_versions":["202511041601","202511041800"]},"config":{}}
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"

// swagger:operation PUT /1.0/applications/{name} applications applications_put_application
//
//	Update application configuration
//
//	Updates an application's configuration.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	  - in: body
//	    name: configuration
//	    description: Application configuration
//	    required: true
//	    schema:
//	      type: object
//	      properties:
//	        config:
//	          type: object
//	          description: The application configuration
//	          example: {"logging":{"debug":false,"verbose":true},"lxcfs":{"cpu_shares":false,"load_average":true}}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsEndpoint(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Handle the request.
	switch r.Method {
	case http.MethodGet:
		resp, err := app.Get(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		// This is a bit ugly, but is the cleanest way to generically report
		// if an application is primary or not via the REST API without
		// resorting to reflection hacks.
		switch r := resp.(type) {
		case api.Application:
			r.State.IsPrimary = app.IsPrimary()
			resp = r
		case api.ApplicationIncus:
			r.State.IsPrimary = app.IsPrimary()
			resp = r
		case api.ApplicationOpenFGA:
			r.State.IsPrimary = app.IsPrimary()
			resp = r
		default:
			_ = response.InternalError(fmt.Errorf("unrecognized application type %T", resp)).Render(w)

			return
		}

		_ = response.SyncResponse(true, resp).Render(w)
	case http.MethodPut:
		dest := app.Struct()

		decoder := json.NewDecoder(r.Body)

		err = decoder.Decode(dest)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		// Apply the configuration update.
		if app.IsPrimary() {
			// If we're updating the primary application's configuration, run in its own gofunc
			// to allow the HTTP request time to properly return without causing an EOF on the client-side.
			go func() { //nolint:contextcheck,gosec
				time.Sleep(1 * time.Second)

				ctx := context.Background() // Must use our own context here.

				err := app.UpdateConfig(ctx, dest)
				if err != nil {
					slog.ErrorContext(ctx, "Failed to update configuration for application '"+name+"'", "error", err)
				}
			}()
		} else {
			err = app.UpdateConfig(r.Context(), dest)
			if err != nil {
				_ = response.InternalError(err).Render(w)

				return
			}
		}

		_ = response.EmptySyncResponse.Render(w)
	default:
		_ = response.NotImplemented(nil).Render(w)

		return
	}
}

// swagger:operation POST /1.0/applications/{name}/:action applications applications_post_action
//
//	Perform an application-specific action
//
//	Triggers the given application to perform a specific task.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	  - in: body
//	    name: action
//	    description: Action to perform
//	    required: true
//	    schema:
//	      $ref: "#/definitions/ApplicationAction"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsAction(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Trigger the specific action.
	data := api.ApplicationAction{}
	decoder := json.NewDecoder(r.Body)

	err = decoder.Decode(&data)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	err = app.Action(r.Context(), data)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:debug applications applications_post_debug
//
//	Perform debug actions or retrieve debug data for an application
//
//	Triggers a debug action or debug data capture.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsDebug(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Content-Type", "application/json")

		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")

		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Trigger the debug call.
	dest := app.DebugStruct()
	decoder := json.NewDecoder(r.Body)

	err = decoder.Decode(dest)
	if err != nil {
		w.Header().Set("Content-Type", "application/json")

		_ = response.InternalError(err).Render(w)

		return
	}

	_ = app.Debug(r.Context(), dest).Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:factory-reset applications applications_post_reset
//
//	Perform a factory reset of the application
//
//	Factory reset the application. This is a DESTRUCTIVE action and will wipe any local application configuration.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsFactoryReset(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Do the factory reset.
	if app.IsPrimary() {
		// If we're resetting the primary application, run in its own gofunc to allow the HTTP
		// request time to properly return without causing an EOF on the client-side.
		go func() { //nolint:contextcheck,gosec
			time.Sleep(1 * time.Second)

			ctx := context.Background() // Must use our own context here.

			err := app.FactoryReset(ctx)
			if err != nil {
				slog.WarnContext(ctx, "Failed to perform factory reset of application '"+name+"'", "error", err)

				// The primary application may now be unreachable.
				s.state.RequestFallbackListener()
			}
		}()
	} else {
		err = app.FactoryReset(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:restart applications applications_post_restart
//
//	Restart an application
//
//	Triggers a restart of the application.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsRestart(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Trigger the restart.
	if app.IsPrimary() {
		// If we're restarting the primary application, run in its own gofunc to allow the HTTP
		// request time to properly return without causing an EOF on the client-side.
		go func() { //nolint:contextcheck,gosec
			time.Sleep(1 * time.Second)

			ctx := context.Background() // Must use our own context here.

			err := app.Restart(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "Failed to restart application '"+name+"'", "error", err)
			}
		}()
	} else {
		err = app.Restart(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:start applications applications_post_start
//
//	Start an application
//
//	Starts a stopped application.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsStart(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, r.PathValue("name"))
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	err = app.Start(r.Context())
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:stop applications applications_post_stop
//
//	Stop an application
//
//	Stops the application until it is started again or the system is rebooted.
//	The primary application can only be stopped while the fallback listener is active.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsStop(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsPrimary() {
		err = app.Stop(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		_ = response.EmptySyncResponse.Render(w)

		return
	}

	// The IncusOS API would otherwise be unreachable until the next reboot.
	if !s.state.System.FallbackListener.State.Active {
		_ = response.BadRequest(errors.New("the fallback listener must be active before stopping the primary application")).Render(w)

		return
	}

	// Stop in the background so the request can return before the HTTP endpoint goes away.
	go func() { //nolint:contextcheck,gosec
		time.Sleep(1 * time.Second)

		ctx := context.Background() // Must use our own context here.

		err := app.Stop(ctx)
		if err != nil {
			slog.ErrorContext(ctx, "Failed to stop application '"+name+"'", "error", err)
		}
	}()

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:backup applications applications_post_backup
//
//	Generate an application backup
//
//	Generate and return a `gzip` compressed tar archive backup for the application.
//
//	A full backup may be quite large depending on what artifacts or updates are locally cached by the application.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	  - application/gzip
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	  - in: body
//	    name: configuration
//	    description: Backup configuration
//	    required: false
//	    schema:
//	      type: object
//	      example: {"complete":true}
//	responses:
//	  "200":
//	    description: gzip'ed tar archive
//	    schema:
//	      type: file
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsBackup(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	type backupStruct struct {
		Complete bool `json:"complete"`
	}

	config := &backupStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err = json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	// Once we begin streaming the tar archive back to the user,
	// we can no longer return a nice error message if something
	// goes wrong. So, first generate the archive and dump everything
	// to /dev/null. If any error is reported, we can return it to the
	// user. We can't buffer in-memory or on-disk since we don't know
	// how large the archive might be and we don't want to DOS ourselves.
	err = app.GetBackup(io.Discard, config.Complete)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	w.Header().Set("Content-Type", "application/gzip")

	// From this point onwards we cannot return any nice errors
	// to the user, since we will have already begun streaming
	// the tar archive to them.

	err = app.GetBackup(w, config.Complete)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}
}

// swagger:operation POST /1.0/applications/{name}/:restore applications applications_post_restore
//
//	Restore an application backup
//
//	Restore a `gzip` compressed tar archive backup for the application. After a successful restore, the application will be restarted.
//
//	Remember to properly set the `Content-Type: application/gzip` HTTP header.
//
//	---
//	consumes:
//	  - application/gzip
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	  - in: body
//	    name: gzip tar archive
//	    description: Application backup to restore
//	    required: true
//	    schema:
//	      type: string
//	      format: binary
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Load the application.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Restore the application's backup.
	err = app.RestoreBackup(r.Body)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:remove applications applications_post_remove
//
//	Remove an application
//
//	Uninstall a non-primary application that is currently installed.
//
//	---
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application to be removed
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsRemove(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Check if the application is valid.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Remove the application.
	err = applications.UninstallApplication(r.Context(), s.state, name)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:check-update applications applications_post_check_update
//
//	Check for application update
//
//	Trigger a manual check for an update of the given application, and apply it if found.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsCheckUpdate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Check if the application is valid.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Check for and apply application update.
	if app.IsPrimary() {
		// If we're updating the primary application, run in its own gofunc to allow the HTTP
		// request time to properly return without causing an EOF on the client-side.
		go func() { //nolint:contextcheck,gosec
			time.Sleep(1 * time.Second)

			ctx := context.Background() // Must use our own context here.

			err := update.CheckApplications(ctx, s.state, []string{name}, providers.LatestVersion, true, false)
			if err != nil {
				slog.ErrorContext(ctx, "Failed to check for updates for application '"+name+"'", "error", err)
			}
		}()
	} else {
		err = update.CheckApplications(r.Context(), s.state, []string{name}, providers.LatestVersion, true, false)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/applications/{name}/:switch-version applications applications_post_switch_version
//
//	Configure the version of the application
//
//	Switch the version of the application to a version available locally on disk. If no version is
//	specified, attempt to rollback to the prior available version of the application.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: path
//	    name: name
//	    description: Application name
//	    required: true
//	    type: string
//	  - in: body
//	    name: application
//	    description: Optional exact version to switch to
//	    required: false
//	    schema:
//	      type: object
//	      example: {"version": "202603201831"}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "404":
//	    $ref: "#/responses/NotFound"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiApplicationsSwitchVersion(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	name := r.PathValue("name")

	// Check if the application is valid.
	app, err := applications.Load(r.Context(), s.state, name)
	if err != nil {
		_ = response.NotFound(nil).Render(w)

		return
	}

	if !app.IsInstalled() {
		_ = response.NotFound(nil).Render(w)

		return
	}

	// Get the specific application version to switch to, if specified.
	type versionInfo struct {
		Version string `json:"version"`
	}

	vi := &versionInfo{}

	counter := &countWrapper{ReadCloser: r.Body}

	err = json.NewDecoder(counter).Decode(vi)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	// Switch the application version.
	err = app.SwitchVersion(vi.Version)
	if err != nil {
		_ = response.BadRequest(err).Render(w)

		return
	}

	// Reload sysext images pickup the new application version.
	err = applications.RefreshExtensions(r.Context(), s.state)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Persist the new version so it survives an unclean restart.
	err = s.state.Save()
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Restart the application
	if app.IsPrimary() {
		// If we're restarting the primary application, run in its own gofunc to allow the HTTP
		// request time to properly return without causing an EOF on the client-side.
		go func() { //nolint:contextcheck,gosec
			time.Sleep(1 * time.Second)

			ctx := context.Background() // Must use our own context here.

			err := app.Restart(ctx)
			if err != nil {
				slog.ErrorContext(ctx, "Failed to restart application '"+name+"'", "error", err)
			}
		}()
	} else {
		err = app.Restart(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}
	}

	_ = response.EmptySyncResponse.Render(w)
}
