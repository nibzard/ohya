package cloudclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
)

var replicaID = regexp.MustCompile("^[a-zA-Z0-9_-]+$")

type ReplicaToken struct {
	ID    string `json:"token_id"`
	Token string `json:"token"`
	HubID string `json:"hub_id"`
}

func (c *Client) replicaRequest(ctx context.Context, hub, bearer, id string) (*http.Response, error) {
	if err := ValidateEndpoint(c.Endpoint); err != nil {
		return nil, errors.New("cloudclient: invalid replica endpoint")
	}
	u, err := url.Parse(c.Endpoint)
	if err != nil || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || !replicaID.MatchString(hub) || bearer == "" {
		return nil, errors.New("cloudclient: invalid replica endpoint, hub or credential")
	}
	method, path := http.MethodPost, c.Endpoint+"/v1/hubs/"+hub+"/replica-tokens"
	if id != "" {
		if !replicaID.MatchString(id) {
			return nil, errors.New("cloudclient: invalid replica token ID")
		}
		method, path = http.MethodDelete, path+"/"+id
	}
	req, err := http.NewRequestWithContext(ctx, method, path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	client := *c.httpClient()
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		resp.Body.Close()
		return nil, fmt.Errorf("cloudclient: replica token request returned status %d", resp.StatusCode)
	}
	return resp, nil
}

func (c *Client) MintReplicaToken(ctx context.Context, hub, bearer string) (ReplicaToken, error) {
	resp, err := c.replicaRequest(ctx, hub, bearer, "")
	if err != nil {
		return ReplicaToken{}, err
	}
	defer resp.Body.Close()
	var grant ReplicaToken
	b, err := io.ReadAll(io.LimitReader(resp.Body, 8193))
	if err != nil || len(b) > 8192 || json.Unmarshal(b, &grant) != nil || grant.HubID != hub || !replicaID.MatchString(grant.ID) || grant.Token == bearer || !replicaID.MatchString(grant.Token) {
		return ReplicaToken{}, errors.New("cloudclient: invalid replica token response")
	}
	return grant, nil
}

func (c *Client) RevokeReplicaToken(ctx context.Context, hub, bearer, id string) error {
	if id == "" {
		return errors.New("cloudclient: missing replica token ID")
	}
	resp, err := c.replicaRequest(ctx, hub, bearer, id)
	if err != nil {
		return err
	}
	return resp.Body.Close()
}
