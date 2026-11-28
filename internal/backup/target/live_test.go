//go:build live

// Tests against real providers:
//
//	OWNPANEL_LIVE_S3_ENDPOINT=https://fsn1.your-objectstorage.com \
//	OWNPANEL_LIVE_S3_REGION=fsn1 OWNPANEL_LIVE_S3_BUCKET=… \
//	OWNPANEL_LIVE_S3_ACCESS_KEY=… OWNPANEL_LIVE_S3_SECRET_KEY=… \
//	go test -tags live -run Live ./internal/backup/target
//
//	OWNPANEL_LIVE_SFTP_ADDR=u12345.your-storagebox.de:23 \
//	OWNPANEL_LIVE_SFTP_USER=u12345 \
//	OWNPANEL_LIVE_SFTP_PASSWORD=… (or OWNPANEL_LIVE_SFTP_KEY=path/to/key) \
//	OWNPANEL_LIVE_SFTP_HOSTKEY="$(ssh-keyscan -p 23 u12345.your-storagebox.de 2>/dev/null)" \
//	OWNPANEL_LIVE_SFTP_ROOT=existing-directory \
//	go test -tags live -run Live ./internal/backup/target
//
// Each test writes below a new random prefix (S3) or into ROOT (SFTP, which
// should be empty) and removes what it wrote.

package target

import (
	"os"
	"testing"
)

func TestLiveS3(t *testing.T) {
	bucket := os.Getenv("OWNPANEL_LIVE_S3_BUCKET")
	if bucket == "" {
		t.Skip("OWNPANEL_LIVE_S3_BUCKET not set")
	}
	roundTrip(t, Config{
		Kind: S3, Endpoint: os.Getenv("OWNPANEL_LIVE_S3_ENDPOINT"), Region: os.Getenv("OWNPANEL_LIVE_S3_REGION"),
		Bucket: bucket, Prefix: randomName(),
		AccessKeyID: os.Getenv("OWNPANEL_LIVE_S3_ACCESS_KEY"), SecretAccessKey: os.Getenv("OWNPANEL_LIVE_S3_SECRET_KEY"),
	})
}

func TestLiveSFTP(t *testing.T) {
	addr := os.Getenv("OWNPANEL_LIVE_SFTP_ADDR")
	if addr == "" {
		t.Skip("OWNPANEL_LIVE_SFTP_ADDR not set")
	}
	cfg := Config{
		Kind: SFTP, Address: addr, User: os.Getenv("OWNPANEL_LIVE_SFTP_USER"),
		Password: os.Getenv("OWNPANEL_LIVE_SFTP_PASSWORD"),
		HostKeys: hostKeys(os.Getenv("OWNPANEL_LIVE_SFTP_HOSTKEY")), Root: os.Getenv("OWNPANEL_LIVE_SFTP_ROOT"),
	}
	if kf := os.Getenv("OWNPANEL_LIVE_SFTP_KEY"); kf != "" {
		key, err := os.ReadFile(kf)
		if err != nil {
			t.Fatal(err)
		}
		cfg.PrivateKey = string(key)
	}
	roundTrip(t, cfg)
}
