package routes

import (
	"encoding/json"
	"net/http"

	"windshift/internal/version"
)

// RegisterMiscRoutes registers miscellaneous routes (homepage, reviews, calendar, custom fields, etc.).
func RegisterMiscRoutes(deps *Deps) {
	api := deps.API
	auth := deps.AuthMiddleware.RequireAuth
	admin := deps.PermissionMiddleware.RequireSystemAdmin()

	// Homepage endpoint
	api.HandleH("GET /homepage", auth(http.HandlerFunc(deps.Misc.Homepage.GetHomepage)))

	// Review endpoints
	api.HandleH("GET /reviews", auth(http.HandlerFunc(deps.Misc.Review.GetReviews)))
	api.HandleH("POST /reviews", auth(http.HandlerFunc(deps.Misc.Review.CreateReview)))
	api.HandleH("GET /reviews/completed-items", auth(http.HandlerFunc(deps.Misc.Review.GetCompletedItems)))
	api.HandleH("GET /reviews/{id}", auth(http.HandlerFunc(deps.Misc.Review.GetReview)))
	api.HandleH("PUT /reviews/{id}", auth(http.HandlerFunc(deps.Misc.Review.UpdateReview)))
	api.HandleH("DELETE /reviews/{id}", auth(http.HandlerFunc(deps.Misc.Review.DeleteReview)))

	// Calendar feed endpoints
	api.HandleH("GET /calendar/feed/token", auth(http.HandlerFunc(deps.Misc.CalendarFeed.GetFeedToken)))
	api.HandleH("POST /calendar/feed/token", auth(http.HandlerFunc(deps.Misc.CalendarFeed.CreateFeedToken)))
	api.HandleH("DELETE /calendar/feed/token", auth(http.HandlerFunc(deps.Misc.CalendarFeed.RevokeFeedToken)))
	// Public endpoint - uses token auth, no session required
	api.HandleH("GET /calendar/feed/{token}", deps.CalendarFeedLimiter.Limit(http.HandlerFunc(deps.Misc.CalendarFeed.ServeICSFeed)))

	// Custom field endpoints
	api.HandleH("POST /admin/custom-fields", admin(http.HandlerFunc(deps.Misc.CustomField.Create)))
	api.HandleH("PUT /admin/custom-fields/{id}", admin(http.HandlerFunc(deps.Misc.CustomField.Update)))
	api.HandleH("DELETE /admin/custom-fields/{id}", admin(http.HandlerFunc(deps.Misc.CustomField.Delete)))
	api.HandleH("PUT /admin/custom-fields/settings", admin(http.HandlerFunc(deps.Misc.CustomField.UpdateSettings)))

	// Setup endpoints
	api.HandleH("GET /setup/status", deps.SetupLimiter.Limit(http.HandlerFunc(deps.Admin.Setup.GetSetupStatus)))
	api.HandleH("POST /setup/complete", deps.SetupLimiter.Limit(deps.PermissionMiddleware.RequireSetupNotComplete()(http.HandlerFunc(deps.Admin.Setup.CompleteInitialSetup))))
	api.HandleH("GET /setup/modules", auth(http.HandlerFunc(deps.Admin.Setup.GetModuleSettings)))
	api.HandleH("PUT /setup/modules", admin(http.HandlerFunc(deps.Admin.Setup.UpdateModuleSettings)))
	api.HandleH("GET /admin/setup-wizard", admin(http.HandlerFunc(deps.Admin.Setup.GetSetupWizardState)))
	api.HandleH("POST /admin/setup-wizard", admin(http.HandlerFunc(deps.Admin.Setup.UpdateSetupWizardState)))
	api.HandleH("POST /admin/setup-wizard/workspace", admin(http.HandlerFunc(deps.Admin.Setup.CreateSetupWizardWorkspace)))

	// AI features config (admin)
	api.HandleH("GET /admin/ai-features", admin(http.HandlerFunc(deps.Admin.Setup.GetAIFeaturesConfig)))
	api.HandleH("PUT /admin/ai-features", admin(http.HandlerFunc(deps.Admin.Setup.UpdateAIFeaturesConfig)))

	// System endpoints
	api.HandleH("POST /shutdown", admin(http.HandlerFunc(deps.Admin.System.Shutdown)))

	// Version endpoint — public, no auth required. Returns build-time
	// metadata so clients can detect when a newer release is available.
	api.HandleH("GET /version", http.HandlerFunc(versionHandler))

	// Public branding projection (site title + active theme logos) for the
	// login, boot, and authenticated shell surfaces.
	if deps.Admin.GeneralSettings != nil {
		api.HandleH("GET /branding", http.HandlerFunc(deps.Admin.GeneralSettings.GetBranding))
	}

	// Hosted runner install script (WI-313) — public, no auth required: it
	// contains no secrets, just the server's public URL + image references.
	// The registration token travels as a flag the operator passes to bash.
	api.HandleH("GET /runner-install.sh", http.HandlerFunc(deps.Misc.RunnerInstall.ServeScript))
}

func versionHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(map[string]string{
		"version": version.Version,
		"commit":  version.Commit,
		"date":    version.Date,
		"name":    version.ReleaseName,
	})
}
