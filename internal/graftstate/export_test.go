package graftstate

// cached reports whether c holds an entry for repo.
func cached(c *Cache, repo string) bool {
	_, ok, _ := c.s.Get(repo)
	return ok
}
