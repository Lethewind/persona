package extwire

// The model catalog routes an extension's token may call, and the scope each needs. The dedicated catalog is a
// redacted snapshot; the provider list keeps only online model ids and capabilities. Full configuration, profiles,
// launcher details and every write stay for full credentials only.
func init() {
	addRouteScopes(map[string]string{
		"GET /api/v1/model-config/catalog":               ScopeModelsCatalogRead,
		"GET /api/v1/model-config/providers/{id}/models": ScopeModelsCatalogRead,
	})
}
