package infratest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials/stscreds"
	"github.com/aws/aws-sdk-go-v2/service/iam"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	s3types "github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/aws-sdk-go-v2/service/sts"
	"github.com/aws/smithy-go"
)

type outputs struct {
	BucketName    string
	KMSKeyARN     string
	WriterRoleARN string
}

func loadOutputs(t *testing.T) outputs {
	t.Helper()
	path := os.Getenv("INFRA_TEST_OUTPUTS")
	if path == "" {
		t.Skip("INFRA_TEST_OUTPUTS is not set; run tools/infra-test/run.sh")
	}
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	raw, err := root.ReadFile(filepath.Base(path))
	if err != nil {
		t.Fatal(err)
	}
	var tf map[string]struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(raw, &tf); err != nil {
		t.Fatal(err)
	}
	o := outputs{BucketName: tf["bucket_name"].Value, KMSKeyARN: tf["kms_key_arn"].Value, WriterRoleARN: tf["writer_role_arn"].Value}
	if o.BucketName == "" || o.KMSKeyARN == "" || o.WriterRoleARN == "" {
		t.Fatalf("missing outputs in %s: %+v", path, o)
	}
	return o
}

func adminConfig(t *testing.T) aws.Config {
	t.Helper()
	cfg, err := config.LoadDefaultConfig(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	id, err := sts.NewFromConfig(cfg).GetCallerIdentity(t.Context(), &sts.GetCallerIdentityInput{})
	if err != nil {
		t.Fatal(err)
	}
	if aws.ToString(id.Account) != "000000000000" {
		t.Fatalf("not the emulator: account %s", aws.ToString(id.Account))
	}
	return cfg
}

func asRole(t *testing.T, admin aws.Config, roleARN string) *s3.Client {
	t.Helper()
	cfg := admin.Copy()
	cfg.Credentials = aws.NewCredentialsCache(stscreds.NewAssumeRoleProvider(sts.NewFromConfig(admin), roleARN))
	return s3.NewFromConfig(cfg)
}

func isAccessDenied(err error) bool {
	var apiErr smithy.APIError
	return errors.As(err, &apiErr) && apiErr.ErrorCode() == "AccessDenied"
}

func put(ctx context.Context, c *s3.Client, bucket, key, body string) (*s3.PutObjectOutput, error) {
	return c.PutObject(ctx, &s3.PutObjectInput{Bucket: &bucket, Key: &key, Body: strings.NewReader(body)})
}

func TestWriterRoleStoresObjectsEncryptedWithTheModuleKey(t *testing.T) {
	o := loadOutputs(t)
	writer := asRole(t, adminConfig(t), o.WriterRoleARN)
	key := "wal/000000010000000000000001"

	if _, err := put(t.Context(), writer, o.BucketName, key, "wal segment"); err != nil {
		t.Fatalf("put as writer: %v", err)
	}
	head, err := writer.HeadObject(t.Context(), &s3.HeadObjectInput{Bucket: &o.BucketName, Key: &key})
	if err != nil {
		t.Fatalf("head as writer: %v", err)
	}
	if head.ServerSideEncryption != s3types.ServerSideEncryptionAwsKms {
		t.Errorf("encryption = %q, want aws:kms", head.ServerSideEncryption)
	}
	if aws.ToString(head.SSEKMSKeyId) != o.KMSKeyARN {
		t.Errorf("KMS key = %q, want %q", aws.ToString(head.SSEKMSKeyId), o.KMSKeyARN)
	}
	got, err := writer.GetObject(t.Context(), &s3.GetObjectInput{Bucket: &o.BucketName, Key: &key})
	if err != nil {
		t.Fatalf("get as writer: %v", err)
	}
	defer got.Body.Close()
	body, _ := io.ReadAll(got.Body)
	if !bytes.Equal(body, []byte("wal segment")) {
		t.Errorf("body = %q", body)
	}
}

func TestWriterRoleCannotDeleteBackups(t *testing.T) {
	o := loadOutputs(t)
	admin := adminConfig(t)
	key := fmt.Sprintf("base/%d", time.Now().UnixNano())
	created, err := put(t.Context(), s3.NewFromConfig(admin), o.BucketName, key, "base backup")
	if err != nil {
		t.Fatal(err)
	}

	t.Run("canary", func(t *testing.T) {
		deleter := asRole(t, admin, createRole(t, admin, "infra-test-deleter", o.BucketName, "s3:DeleteObject", "s3:DeleteObjectVersion"))
		canaryKey := key + "-canary"
		c, err := put(t.Context(), s3.NewFromConfig(admin), o.BucketName, canaryKey, "x")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := deleter.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: &o.BucketName, Key: &canaryKey, VersionId: c.VersionId}); err != nil {
			t.Fatalf("a role allowed to delete was refused, so a refusal below proves nothing: %v", err)
		}
	})

	writer := asRole(t, admin, o.WriterRoleARN)
	_, err = writer.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: &o.BucketName, Key: &key, VersionId: created.VersionId})
	if !isAccessDenied(err) {
		t.Fatalf("delete version as writer: err = %v, want AccessDenied", err)
	}
	_, err = writer.DeleteObject(t.Context(), &s3.DeleteObjectInput{Bucket: &o.BucketName, Key: &key})
	if !isAccessDenied(err) {
		t.Fatalf("delete as writer: err = %v, want AccessDenied", err)
	}
}

func TestWriterRoleCannotReadOtherBuckets(t *testing.T) {
	o := loadOutputs(t)
	admin := adminConfig(t)
	adminS3 := s3.NewFromConfig(admin)
	other := fmt.Sprintf("infra-test-other-%d", time.Now().UnixNano())
	if _, err := adminS3.CreateBucket(t.Context(), &s3.CreateBucketInput{
		Bucket:                    &other,
		CreateBucketConfiguration: &s3types.CreateBucketConfiguration{LocationConstraint: s3types.BucketLocationConstraintEuCentral1},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := put(t.Context(), adminS3, other, "k", "secret"); err != nil {
		t.Fatal(err)
	}

	t.Run("canary", func(t *testing.T) {
		reader := asRole(t, admin, createRole(t, admin, "infra-test-reader", other, "s3:GetObject"))
		got, err := reader.GetObject(t.Context(), &s3.GetObjectInput{Bucket: &other, Key: aws.String("k")})
		if err != nil {
			t.Fatalf("a role allowed to read was refused, so a refusal below proves nothing: %v", err)
		}
		_ = got.Body.Close()
	})

	writer := asRole(t, admin, o.WriterRoleARN)
	_, err := writer.GetObject(t.Context(), &s3.GetObjectInput{Bucket: &other, Key: aws.String("k")})
	if !isAccessDenied(err) {
		t.Fatalf("get from another bucket as writer: err = %v, want AccessDenied", err)
	}
}

func createRole(t *testing.T, admin aws.Config, name, bucket string, actions ...string) string {
	t.Helper()
	c := iam.NewFromConfig(admin)
	trust := `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":{"AWS":"arn:aws:iam::000000000000:root"},"Action":"sts:AssumeRole"}]}`
	role, err := c.CreateRole(t.Context(), &iam.CreateRoleInput{RoleName: &name, AssumeRolePolicyDocument: &trust})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, _ = c.DeleteRolePolicy(ctx, &iam.DeleteRolePolicyInput{RoleName: &name, PolicyName: aws.String("p")})
		_, _ = c.DeleteRole(ctx, &iam.DeleteRoleInput{RoleName: &name})
	})
	policy, _ := json.Marshal(map[string]any{
		"Version":   "2012-10-17",
		"Statement": []map[string]any{{"Effect": "Allow", "Action": actions, "Resource": "arn:aws:s3:::" + bucket + "/*"}},
	})
	if _, err := c.PutRolePolicy(t.Context(), &iam.PutRolePolicyInput{RoleName: &name, PolicyName: aws.String("p"), PolicyDocument: aws.String(string(policy))}); err != nil {
		t.Fatal(err)
	}
	return aws.ToString(role.Role.Arn)
}
