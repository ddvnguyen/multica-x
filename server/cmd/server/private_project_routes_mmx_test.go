package main

func init() {
	// Fork-owned (M-1240): register the intake route probe entry so the
	// upstream private_project_routes_test.go diff stays within the ratchet.
	privateProjectRouteRequests["GET /api/workspaces/{id}/issues/{issueId}/intake"] = privateRouteRequest{
		params: map[string]privateRouteResolver{
			"issues/{issueId}": func(f *privateRouteFixture, caller string) string { return seedMmxTaskIntake(f) },
		},
	}
	// M-1312: server-global mmx_* feature flag key, not project-scoped.
	routeParamsOutsideProjects["feature-flags/{key}"] = outsideProjectParam{
		why: "server-global mmx_* feature flag key, not project-scoped",
	}
}
