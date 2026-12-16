package replica

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/nibzard/ohya/internal/cloudclient"
	"github.com/nibzard/ohya/internal/durablefile"
)

func ConnectCloud(ctx context.Context, dir string, client *cloudclient.Client, hub, bearer string) error {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	unlock, err := lockSync(dir)
	if err != nil {
		return err
	}
	defer unlock()
	cfg, err := LoadConfig(dir)
	if err == nil {
		if cfg.HubID != hub || cfg.EndpointURL != client.Endpoint {
			return errors.New("replica: this directory belongs to another hub or endpoint. Use a separate --state directory")
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	for _, path := range []string{ConfigPath(dir), DBPath(dir), StatePath(dir), nextStatePath(dir)} {
		if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
			return errors.New("replica: incomplete local enrollment. Use a separate --state directory")
		}
	}
	if bearer == "" {
		return errors.New("replica: set the cloud token environment variable for first enrollment")
	}
	grant, err := client.MintReplicaToken(ctx, hub, bearer)
	if err != nil {
		return err
	}
	cfg = Config{EndpointURL: client.Endpoint, HubID: hub, Token: grant.Token, TokenID: grant.ID}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err == nil {
		created, writeErr := durablefile.CreateExclusive(ConfigPath(dir), data)
		if created {
			return writeErr
		}
		err = writeErr
		if err == nil {
			err = errors.New("replica: configuration changed during enrollment")
		}
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if revokeErr := client.RevokeReplicaToken(cleanup, hub, bearer, grant.ID); revokeErr != nil {
		return fmt.Errorf("replica: revoke token %s on the hub after a local save failure: %w", grant.ID, err)
	}
	return err
}
