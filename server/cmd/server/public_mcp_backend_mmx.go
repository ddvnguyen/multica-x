package main

import (
	"net/http"

	"github.com/go-chi/chi/v5"
	"github.com/multica-ai/multica/server/internal/handler"
	"github.com/multica-ai/multica/server/internal/middleware"
	db "github.com/multica-ai/multica/server/pkg/db/generated"
)

// newPublicMCPBackendRouter builds the strictly allowlisted in-process router
// invoked by the public MCP gateway. Sensitive routes (billing, PAT minting,
// agent secrets, member admin, destructive deletes) are intentionally absent.
func newPublicMCPBackendRouter(h *handler.Handler, queries *db.Queries) http.Handler {
	r := chi.NewRouter()
	r.Get("/api/workspaces", h.ListWorkspaces)
	r.With(middleware.RequireWorkspaceMemberFromURL(queries, "id")).Get("/api/workspaces/{id}/members", h.ListMembersWithUser)

	r.Group(func(r chi.Router) {
		r.Use(middleware.RequireWorkspaceMember(queries))

		r.Route("/api/issues", func(r chi.Router) {
			r.Get("/search", h.SearchIssues)
			r.Get("/", h.ListIssues)
			r.Post("/", h.CreateIssue)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.GetIssue)
				r.Put("/", h.UpdateIssue)
				r.Post("/description/edits", h.EditIssueDescription)
				r.Get("/comments", h.ListComments)
				r.Get("/comments/{commentId}", h.GetIssueComment)
				r.Get("/pinned-comments", h.ListPinnedComments)
				r.Post("/comments", h.CreateComment)
			})
		})

		r.Route("/api/docs", func(r chi.Router) {
			r.Use(h.PreferTrigger)
			r.Get("/", h.ListDocTree)
			r.Get("/search", h.SearchDocs)
			r.Post("/", h.CreateDoc)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.GetDoc)
				r.Patch("/", h.UpdateDoc)
				r.Post("/edits", h.EditDoc)
			})
		})

		r.Route("/api/projects", func(r chi.Router) {
			r.Get("/search", h.SearchProjects)
			r.Get("/", h.ListProjects)
			r.Route("/{id}", func(r chi.Router) {
				r.Get("/", h.GetProject)
				r.Get("/resources", h.ListProjectResources)
			})
		})

		r.Get("/api/agents", h.ListAgents)
		r.Get("/api/squads", h.ListSquads)
	})
	return r
}
