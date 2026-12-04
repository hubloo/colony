package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

// EmptyBucket removes every object of a bucket of Garage.
func EmptyBucket(ctx context.Context, endpoint, bucket, accessKey, secretKey string) error {
	client, err := minio.New(strings.TrimPrefix(endpoint, "http://"), &minio.Options{
		Creds:        credentials.NewStaticV4(accessKey, secretKey, ""),
		Region:       Region,
		BucketLookup: minio.BucketLookupPath,
	})
	if err != nil {
		return fmt.Errorf("s3 client: %w", err)
	}
	objects := client.ListObjects(ctx, bucket, minio.ListObjectsOptions{Recursive: true})
	for e := range client.RemoveObjects(ctx, bucket, objects, minio.RemoveObjectsOptions{}) {
		if e.Err != nil {
			return fmt.Errorf("empty %s: %w", bucket, e.Err)
		}
	}
	return nil
}

// Release gives back the parts an environment holds: its databases dropped, its Redis database
// emptied, its vhost, its bucket and its key removed, its mails deleted, its NATS account removed.
// A part of a service the workspace no longer runs went with its container; a part never made, or
// given back already, is left alone.
func (s *workspaces) Release(ctx context.Context, workspace string, parts []Part) error {
	if len(parts) == 0 {
		return nil
	}
	declared, err := s.Up(ctx, workspace)
	if err != nil {
		return err
	}
	for _, p := range parts {
		if d, ok := declared[p.Service]; !ok || d.Service.Type != p.Type {
			continue
		}
		if err := s.release(ctx, workspace, p); err != nil {
			return fmt.Errorf("give back %s of %s: %w", p.Name, p.Service, err)
		}
		s.gone(workspace, p)
	}
	return nil
}

// The names of the parts Release gives back: a part read from a record is checked before it
// reaches a container.
var (
	bucketName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	envName    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
)

func (s *workspaces) release(ctx context.Context, workspace string, p Part) error {
	switch p.Type {
	case Postgres:
		return s.drop(ctx, workspace, p.Service, p.Name)
	case Redis:
		n, err := strconv.Atoi(p.Name)
		if err != nil || n < 1 || n >= RedisDatabases {
			return fmt.Errorf("redis database %q: not a number of the workspace", p.Name)
		}
		if _, err := s.exec(ctx, workspace, p.Service, "redis-cli", "-n", p.Name, "FLUSHDB"); err != nil {
			return err
		}
	case AMQP:
		if !envName.MatchString(p.Name) {
			return fmt.Errorf("vhost %q: not the name of an environment", p.Name)
		}
		if _, err := s.exec(ctx, workspace, p.Service, "lavinmqctl", "delete_vhost", p.Name); err != nil && !strings.Contains(err.Error(), "not found") {
			return err
		}
	case S3:
		if !bucketName.MatchString(p.Name) {
			return fmt.Errorf("bucket %q: not the bucket of an environment", p.Name)
		}
		return s.releaseBucket(ctx, workspace, p)
	case SMTP:
		return s.releaseMails(ctx, workspace, p)
	case NATS:
		if !identifier.MatchString(p.Name) {
			return fmt.Errorf("account %q: not the account of an environment", p.Name)
		}
		return s.dropAccount(ctx, workspace, p)
	}
	return nil
}

// releaseBucket empties the bucket of an environment, then deletes it and its key; one never made
// is left alone.
func (s *workspaces) releaseBucket(ctx context.Context, workspace string, p Part) error {
	info, err := s.exec(ctx, workspace, p.Service, "/garage", "key", "info", "--show-secret", p.Name)
	if err != nil {
		return nil //nolint:nilerr // no key: the environment never had its bucket
	}
	id, secret := keyID.FindStringSubmatch(info), keySecret.FindStringSubmatch(info)
	if id == nil || secret == nil {
		return fmt.Errorf("%w: the key of %s", ErrGarage, p.Name)
	}
	address, err := s.Address(workspace, p.Service, defaultPorts[S3])
	if err != nil {
		return err
	}
	if err := s.empty(ctx, "http://"+address, p.Name, id[1], secret[1]); err != nil {
		return err
	}
	if _, err := s.exec(ctx, workspace, p.Service, "/garage", "bucket", "delete", "--yes", p.Name); err != nil {
		return err
	}
	_, err = s.exec(ctx, workspace, p.Service, "/garage", "key", "delete", "--yes", p.Name)
	return err
}

type mailpitMessage struct {
	ID       string `json:"ID"`
	Username string `json:"Username"`
}

// releaseMails deletes the mails an environment sent, found by the SMTP login it used.
func (s *workspaces) releaseMails(ctx context.Context, workspace string, p Part) error {
	address, err := s.Address(workspace, p.Service, mailpitAPI)
	if err != nil {
		return err
	}
	api := "http://" + address + "/api/v1/messages"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, api+"?limit=10000", http.NoBody)
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	var list struct {
		Messages []mailpitMessage `json:"messages"`
	}
	err = json.NewDecoder(resp.Body).Decode(&list)
	_ = resp.Body.Close()
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	var ids []string
	for _, m := range list.Messages {
		if m.Username == p.Name {
			ids = append(ids, m.ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	body, _ := json.Marshal(map[string][]string{"IDs": ids})
	req, err = http.NewRequestWithContext(ctx, http.MethodDelete, api, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err = s.http.Do(req)
	if err != nil {
		return fmt.Errorf("mailpit: %w", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("mailpit: delete: %s", resp.Status)
	}
	return nil
}
