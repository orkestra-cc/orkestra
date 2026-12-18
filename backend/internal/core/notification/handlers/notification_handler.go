package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/orkestra/backend/internal/core/notification/models"
	"github.com/orkestra/backend/internal/core/notification/repository"
	"github.com/orkestra/backend/internal/core/notification/services"
	"github.com/orkestra/backend/internal/shared/errcode"
)

// NotificationHandler exposes admin + user endpoints for the notification module.
type NotificationHandler struct {
	svc *services.NotificationService
}

func NewNotificationHandler(svc *services.NotificationService) *NotificationHandler {
	return &NotificationHandler{svc: svc}
}

// --- Admin endpoints ---

type listNotificationsRequest struct {
	Category string `query:"category" doc:"Filter by category (exact)"`
	Status   string `query:"status" doc:"Filter by status: queued, sent, failed, suppressed"`
	Type     string `query:"type" doc:"Filter by send type: transactional, marketing"`
	Sender   string `query:"sender" doc:"Filter by sender profile slug"`
	Address  string `query:"address" maxLength:"254" doc:"Keep rows whose recipient address contains this text (case-insensitive, literal)"`
	Skip     int64  `query:"skip" minimum:"0" doc:"Rows to skip, for paging (default 0)"`
	Limit    int64  `query:"limit" doc:"Max rows (default 100, at most 500)"`
}

type listNotificationsResponse struct {
	Body struct {
		Items []*models.NotificationDoc `json:"items"`
		Total int64                     `json:"total" doc:"Rows the filters match, across every page"`
	}
}

func (h *NotificationHandler) ListNotifications(ctx context.Context, req *listNotificationsRequest) (*listNotificationsResponse, error) {
	items, total, err := h.svc.LogRepo().Page(ctx, repository.Filter{
		Category:        req.Category,
		Status:          req.Status,
		Type:            req.Type,
		SenderSlug:      req.Sender,
		AddressContains: req.Address,
	}, req.Skip, req.Limit)
	if err != nil {
		return nil, huma.Error500InternalServerError("list notifications failed", err)
	}
	resp := &listNotificationsResponse{}
	resp.Body.Items = items
	resp.Body.Total = total
	return resp, nil
}

type testEmailRequest struct {
	Body struct {
		To       string `json:"to" doc:"Recipient email address"`
		Subject  string `json:"subject,omitempty" doc:"Optional subject override"`
		BodyText string `json:"bodyText,omitempty" doc:"Optional body override"`
		Sender   string `json:"sender,omitempty" doc:"Sender profile slug to test; empty uses the default (*) profile"`
	}
}

type testEmailResponse struct {
	Body struct {
		Success  bool   `json:"success"`
		Provider string `json:"provider"`
		Sender   string `json:"sender" doc:"Slug of the profile that carried the message"`
		Message  string `json:"message"`
	}
}

func (h *NotificationHandler) SendTestEmail(ctx context.Context, req *testEmailRequest) (*testEmailResponse, error) {
	if req.Body.To == "" {
		return nil, huma.Error400BadRequest("recipient required", nil)
	}
	subject := req.Body.Subject
	if subject == "" {
		subject = "Orkestra test email"
	}
	body := req.Body.BodyText
	if body == "" {
		body = "This is a test email sent from the Orkestra notification module at " + time.Now().Format(time.RFC3339)
	}
	res, err := h.svc.SendTest(ctx, services.TestSendInput{To: req.Body.To, Subject: subject, BodyText: body, Sender: req.Body.Sender})
	if err != nil {
		switch {
		case errors.Is(err, services.ErrAddressSuppressed):
			return nil, errcode.UnprocessableEntity(errcode.NotificationAddressSuppressed, "That address is on the suppression list (marked invalid) and receives no email, a test included.")
		case errors.Is(err, services.ErrSuppressionLookupUnavailable):
			return nil, errcode.ServiceUnavailable(errcode.NotificationSuppressionUnavailable, "The suppression list could not be read, so the test was not sent.")
		case errors.Is(err, services.ErrSenderNotFound):
			return nil, errcode.NotFound(errcode.NotificationSenderNotFound, "No sender profile has that slug.")
		case errors.Is(err, services.ErrNoSenderForCategory), errors.Is(err, services.ErrUnknownDriver), errors.Is(err, services.ErrSenderNotConfigured):
			return nil, errcode.UnprocessableEntity(errcode.NotificationSenderIncomplete, "The sender profile cannot send yet: "+res.Diagnostic)
		default:
			return nil, errcode.New(http.StatusBadGateway, errcode.NotificationSendFailed, "The sender did not accept the test message: "+res.Diagnostic)
		}
	}
	resp := &testEmailResponse{}
	resp.Body.Success = true
	resp.Body.Provider = res.Provider
	resp.Body.Sender = res.SenderSlug
	resp.Body.Message = "Test email dispatched"
	return resp, nil
}

type listTemplatesResponse struct {
	Body struct {
		Items []*models.TemplateDoc `json:"items"`
	}
}

func (h *NotificationHandler) ListTemplates(ctx context.Context, _ *struct{}) (*listTemplatesResponse, error) {
	items, err := h.svc.TemplateService().List(ctx)
	if err != nil {
		return nil, huma.Error500InternalServerError("list templates failed", err)
	}
	resp := &listTemplatesResponse{}
	resp.Body.Items = items
	return resp, nil
}

type getTemplateRequest struct {
	TemplateID string `path:"templateId"`
	Locale     string `query:"locale"`
}

type getTemplateResponse struct {
	Body *models.TemplateDoc `json:"body"`
}

func (h *NotificationHandler) GetTemplate(ctx context.Context, req *getTemplateRequest) (*getTemplateResponse, error) {
	doc, err := h.svc.TemplateService().Get(ctx, req.TemplateID, req.Locale)
	if err != nil {
		return nil, huma.Error404NotFound("template not found", err)
	}
	return &getTemplateResponse{Body: doc}, nil
}

type updateTemplateRequest struct {
	TemplateID string `path:"templateId"`
	Body       struct {
		Locale      string   `json:"locale"`
		Subject     string   `json:"subject"`
		BodyText    string   `json:"bodyText"`
		BodyHTML    string   `json:"bodyHtml"`
		Description string   `json:"description,omitempty"`
		Variables   []string `json:"variables,omitempty"`
	}
}

func (h *NotificationHandler) UpdateTemplate(ctx context.Context, req *updateTemplateRequest) (*getTemplateResponse, error) {
	doc := &models.TemplateDoc{
		TemplateID:  req.TemplateID,
		Locale:      req.Body.Locale,
		Channel:     models.ChannelEmail,
		Subject:     req.Body.Subject,
		BodyText:    req.Body.BodyText,
		BodyHTML:    req.Body.BodyHTML,
		Description: req.Body.Description,
		Variables:   req.Body.Variables,
		IsSystem:    false,
	}
	if err := h.svc.TemplateService().Upsert(ctx, doc); err != nil {
		return nil, huma.Error500InternalServerError("update template failed", err)
	}
	updated, _ := h.svc.TemplateService().Get(ctx, req.TemplateID, req.Body.Locale)
	return &getTemplateResponse{Body: updated}, nil
}

type deleteTemplateRequest struct {
	TemplateID string `path:"templateId"`
	Locale     string `query:"locale"`
}

type emptyResponse struct{}

func (h *NotificationHandler) DeleteTemplate(ctx context.Context, req *deleteTemplateRequest) (*emptyResponse, error) {
	if err := h.svc.TemplateService().Delete(ctx, req.TemplateID, req.Locale); err != nil {
		return nil, huma.Error500InternalServerError("delete template failed", err)
	}
	// Reseed defaults so system templates come back if the deleted one was a system default.
	_ = h.svc.TemplateService().SeedDefaults(ctx)
	return &emptyResponse{}, nil
}

// --- User-facing endpoints ---

type listPreferencesResponse struct {
	Body struct {
		Items []*models.PreferenceDoc `json:"items"`
	}
}

func (h *NotificationHandler) ListMyPreferences(ctx context.Context, _ *struct{}) (*listPreferencesResponse, error) {
	userUUID, _ := ctx.Value("userUUID").(string)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required", nil)
	}
	items, err := h.svc.PreferenceService().List(ctx, userUUID)
	if err != nil {
		return nil, huma.Error500InternalServerError("list preferences failed", err)
	}
	resp := &listPreferencesResponse{}
	resp.Body.Items = items
	return resp, nil
}

type updatePreferenceRequest struct {
	Body struct {
		Category string `json:"category"`
		Channel  string `json:"channel"`
		OptedIn  bool   `json:"optedIn"`
	}
}

func (h *NotificationHandler) UpdateMyPreference(ctx context.Context, req *updatePreferenceRequest) (*emptyResponse, error) {
	userUUID, _ := ctx.Value("userUUID").(string)
	if userUUID == "" {
		return nil, huma.Error401Unauthorized("authentication required", nil)
	}
	channel := req.Body.Channel
	if channel == "" {
		channel = models.ChannelEmail
	}
	if err := h.svc.PreferenceService().Set(ctx, userUUID, req.Body.Category, channel, req.Body.OptedIn); err != nil {
		return nil, huma.Error500InternalServerError("update preference failed", err)
	}
	return &emptyResponse{}, nil
}

// --- Public endpoint ---

type unsubscribeRequest struct {
	Token string `query:"token"`
}

// unsubscribePostRequest is what RFC 8058 §3.2 one-click POST carries. Mail
// providers vary in the content type they send (application/x-www-form-
// urlencoded, multipart/form-data, …) and the RFC guarantees only that the
// body contains the literal "List-Unsubscribe=One-Click" — nothing this
// handler needs to parse. RawBody is declared instead of a typed Body field
// so Huma captures the bytes verbatim without inspecting Content-Type; with
// no separate Body field there is no schema, so the shape of the bytes is
// never validated. The body is never read past the best-effort JSON
// fallback in tokenFromJSONBody, and is otherwise discarded.
//
// Declaring RawBody does make Huma require a *non-empty* body by default
// (op.RequestBody.Required is forced true whenever the field is present) —
// RegisterPublicRoutes turns that back off after registering the operation.
// RFC 8058 does not require a request body, and a proxy or link scanner
// forwarding the request can send Content-Length: 0; rejecting a bodyless
// POST would fail to unsubscribe someone who asked to be unsubscribed, and
// do it silently. See the comment there.
type unsubscribePostRequest struct {
	Token   string `query:"token" doc:"Unsubscribe token; read from the query string first"`
	RawBody []byte `doc:"Opaque provider body, ignored except as a fallback JSON {\"token\":...} source"`
}

type unsubscribeResponse struct {
	Body struct {
		Success bool   `json:"success"`
		Message string `json:"message"`
	}
}

// tokenFromJSONBody best-effort extracts a "token" field from a JSON body.
// It is a fallback for a caller that posts {"token": "..."} directly rather
// than putting the token in the query string. A mail provider's own body
// (form-urlencoded or multipart, carrying "List-Unsubscribe=One-Click") is
// not JSON, so this simply fails to unmarshal and returns "" — that is not
// an error condition, since the query string is the primary source and the
// body is optional either way.
func tokenFromJSONBody(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return ""
	}
	return body.Token
}

// consumeUnsubscribe runs the one sequence both the GET and the POST
// endpoint answer through: services.UnsubscribeService.Consume. The
// response is generic by construction — Consume returns a nil error for an
// unknown, expired or already-used token (see its doc comment), so every
// token state reaches the same success reply below. The one case that does
// NOT reach it is ErrOptoutNotRecorded: a real failure to write the durable
// opt-out, which must not be reported as a successful unsubscribe.
//
// The error is deliberately NOT passed to huma.Error500InternalServerError:
// this route is public and unauthenticated, and Huma serializes an errs
// argument's Error() text verbatim into the response body. Consume's error
// can carry a token UUID or an unscrubbed repository error; neither may
// reach an anonymous caller. Consume has already logged the detail
// server-side (see its doc comment), so nothing is lost by not repeating it
// here — the admin endpoints elsewhere in this file that do pass err are
// all behind RBAC and are not a precedent for a public route.
func (h *NotificationHandler) consumeUnsubscribe(ctx context.Context, token string) (*unsubscribeResponse, error) {
	if err := h.svc.UnsubscribeService().Consume(ctx, token); err != nil {
		return nil, huma.Error500InternalServerError("the opt-out could not be recorded")
	}
	resp := &unsubscribeResponse{}
	resp.Body.Success = true
	resp.Body.Message = "You have been unsubscribed. Security-related emails will still be delivered."
	return resp, nil
}

// Unsubscribe handles the pre-existing GET link mail clients already have
// in delivered messages: same public endpoint, same generic answer,
// now driven through the same Consume sequence the POST endpoint uses.
func (h *NotificationHandler) Unsubscribe(ctx context.Context, req *unsubscribeRequest) (*unsubscribeResponse, error) {
	return h.consumeUnsubscribe(ctx, req.Token)
}

// UnsubscribePost handles RFC 8058 one-click: a mail provider POSTs here
// with a body of "List-Unsubscribe=One-Click" and no session of any kind.
// The token is read from the query string (the URL the provider was given
// in List-Unsubscribe) and, only if absent there, from a JSON body.
func (h *NotificationHandler) UnsubscribePost(ctx context.Context, req *unsubscribePostRequest) (*unsubscribeResponse, error) {
	token := req.Token
	if token == "" {
		token = tokenFromJSONBody(req.RawBody)
	}
	return h.consumeUnsubscribe(ctx, token)
}

// RegisterAdminRoutes registers the admin-only reads (delivery log,
// templates) on an API that has already been gated by notification.log.read
// upstream. The writes beside them need their own key: see
// RegisterAdminTemplateWriteRoutes and RegisterAdminTestEmailRoute.
func (h *NotificationHandler) RegisterAdminRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "notifications-list",
		Method:      http.MethodGet,
		Path:        "/v1/notifications",
		Summary:     "List notification delivery log",
		Description: "One page of the delivery log, newest first, with the number of rows the filters match. A suppressed row carries the reason in `error`: `address_invalid` (the address is on the suppression list), `marketing_optout`, or a category preference. Platform-wide: the log spans every tenant.",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.ListNotifications)

	huma.Register(api, huma.Operation{
		OperationID: "notifications-list-templates",
		Method:      http.MethodGet,
		Path:        "/v1/notifications/templates",
		Summary:     "List notification templates",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.ListTemplates)

	huma.Register(api, huma.Operation{
		OperationID: "notifications-get-template",
		Method:      http.MethodGet,
		Path:        "/v1/notifications/templates/{templateId}",
		Summary:     "Get a notification template",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.GetTemplate)
}

// RegisterAdminTemplateWriteRoutes registers the writes on the system
// email templates. The caller gates them with notification.template.manage
// on top of the admin group's notification.log.read: the delivery log's
// read key alone must not rewrite the platform's templates.
func (h *NotificationHandler) RegisterAdminTemplateWriteRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "notifications-update-template",
		Method:      http.MethodPut,
		Path:        "/v1/notifications/templates/{templateId}",
		Summary:     "Update or override a notification template",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.UpdateTemplate)

	huma.Register(api, huma.Operation{
		OperationID: "notifications-delete-template",
		Method:      http.MethodDelete,
		Path:        "/v1/notifications/templates/{templateId}",
		Summary:     "Delete (and reseed) a notification template",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.DeleteTemplate)
}

// RegisterAdminTestEmailRoute registers the test email. The caller gates it
// with notification.test on top of the admin group's notification.log.read.
func (h *NotificationHandler) RegisterAdminTestEmailRoute(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "notifications-test",
		Method:      http.MethodPost,
		Path:        "/v1/notifications/test",
		Summary:     "Send a test email using the current SMTP settings",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.SendTestEmail)
}

// RegisterUserRoutes registers the per-user endpoints (preferences) on an
// API gated by a plain authentication check.
func (h *NotificationHandler) RegisterUserRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "notifications-my-preferences",
		Method:      http.MethodGet,
		Path:        "/v1/notifications/preferences",
		Summary:     "Get current user's notification preferences",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.ListMyPreferences)

	huma.Register(api, huma.Operation{
		OperationID: "notifications-update-preference",
		Method:      http.MethodPut,
		Path:        "/v1/notifications/preferences",
		Summary:     "Update a notification preference",
		Tags:        []string{"Notifications"},
		Security:    []map[string][]string{{"bearerAuth": {}}},
	}, h.UpdateMyPreference)
}

// RegisterPublicRoutes registers the public unsubscribe endpoints: the GET
// link already delivered in mail footers, and the RFC 8058 one-click POST
// mail providers call directly. Neither carries a Security requirement —
// both are reached by an anonymous mail client, never a signed-in user.
func (h *NotificationHandler) RegisterPublicRoutes(api huma.API) {
	huma.Register(api, huma.Operation{
		OperationID: "notifications-unsubscribe",
		Method:      http.MethodGet,
		Path:        "/v1/notifications/unsubscribe",
		Summary:     "Consume an unsubscribe token",
		Tags:        []string{"Notifications"},
	}, h.Unsubscribe)

	huma.Register(api, huma.Operation{
		OperationID: "notifications-unsubscribe-post",
		Method:      http.MethodPost,
		Path:        "/v1/notifications/unsubscribe",
		Summary:     "Consume an unsubscribe token (RFC 8058 one-click)",
		Tags:        []string{"Notifications"},
		// 4096 is far above anything RFC 8058 §3.2 describes (the body is
		// just "List-Unsubscribe=One-Click", plus whatever a provider pads
		// it with). Without these, declaring RawBody skips Huma's own
		// per-operation defaults (ensureMaxBodyBytes / ensureBodyReadTimeout
		// only run on the typed Body branch), so this public, unauthenticated
		// route would otherwise be the only one in the codebase buffering up
		// to the server-wide 10MB default instead of the 1MB every other
		// route gets, with no per-request read deadline either.
		MaxBodyBytes:    4096,
		BodyReadTimeout: 5 * time.Second,
	}, h.UnsubscribePost)

	// Declaring a RawBody field makes Huma require a *non-empty* body
	// (processInputType forces op.RequestBody.Required = true whenever the
	// field is present, with no struct tag to opt out — see
	// unsubscribePostRequest's doc comment). RFC 8058 compliant providers
	// always send a body, but the RFC does not require one, and a proxy or
	// link scanner forwarding the request can send Content-Length: 0. A 400
	// there would silently fail to unsubscribe someone who asked to be
	// unsubscribed, so a bodyless POST with a valid ?token= must succeed and
	// this turns Required back off.
	//
	// This is not reaching into an unexported internal: huma.Register
	// stores this exact *Operation under api.OpenAPI().Paths[path].Post (via
	// oapi.AddOperation) and the running handler closure copies its fields
	// from that same pointer on every request, so mutating it through the
	// documented api.OpenAPI() accessor after Register returns changes what
	// the live handler sees.
	api.OpenAPI().Paths["/v1/notifications/unsubscribe"].Post.RequestBody.Required = false
}
