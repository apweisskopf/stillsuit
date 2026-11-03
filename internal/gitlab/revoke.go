package gitlab

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
)

// revokeRecord revokes the token of r with the host token. A record with
// an id is revoked by id. A pending record looks up the active tokens by
// its exact name and revokes each one. It never revokes by a pattern or a
// prefix. It returns the revoked ids. No ids and no error means a pending
// record found no active token of its name. That record is kept until it
// expires, because an aborted mint may still create the token.
func revokeRecord(ctx context.Context, c *client, r record) ([]int64, error) {
	if r.ID != 0 {
		if err := revokeID(ctx, c, r.ID); err != nil {
			return nil, err
		}
		return []int64{r.ID}, nil
	}
	q := url.Values{}
	q.Set("search", r.Name)
	q.Set("state", "active")
	q.Set("per_page", "100")
	path := apiPrefix + "/personal_access_tokens"
	b, err := c.call(ctx, http.MethodGet, path, q, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	var list []struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, fmt.Errorf("gitlab: GET %s: parse: %w", path, err)
	}
	var ids []int64
	for _, t := range list {
		// search matches a part of the name. Only the exact name counts.
		if t.Name != r.Name || t.ID <= 0 {
			continue
		}
		if err := revokeID(ctx, c, t.ID); err != nil {
			return nil, err
		}
		ids = append(ids, t.ID)
	}
	return ids, nil
}

// revokeID revokes one token by id. GitLab answers 204 also for a token
// that is already revoked or expired. A 404 means the token no longer
// exists. Both count as revoked.
func revokeID(ctx context.Context, c *client, id int64) error {
	path := apiPrefix + "/personal_access_tokens/" + strconv.FormatInt(id, 10)
	_, err := c.call(ctx, http.MethodDelete, path, nil, nil, http.StatusNoContent, http.StatusNotFound)
	return err
}
