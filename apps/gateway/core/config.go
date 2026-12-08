package core

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type Config struct {
	ListenAddr             string
	MetricsAddr            string
	Issuer                 string
	Audience               string
	ZitadelAdminOrg        string
	JWKSURL                string
	JWKSCacheFile          string
	JWKSConfigMap          string
	JWKSConfigMapNamespace string
	IssuerDialAddr         string
	RoutesNamespace        string
	UsageURL               string
	UsageMaxPending        int
	KafkaBrokers           []string
	TenantStates           string
	KafkaUsername          string
	KafkaPassword          string
	KafkaCAFile            string
}

func GetEnv(key, defaultVal string) string {
	if val := os.Getenv(key); val != "" {
		return val
	}
	return defaultVal
}

func LoadConfig() Config {
	issuer := GetEnv("ISSUER", "")
	maxPending, _ := strconv.Atoi(GetEnv("USAGE_MAX_PENDING", "10000"))
	return Config{
		ListenAddr:             GetEnv("LISTEN_ADDR", ":8080"),
		MetricsAddr:            GetEnv("METRICS_ADDR", ":9090"),
		Issuer:                 issuer,
		Audience:               GetEnv("AUDIENCE", ""),
		ZitadelAdminOrg:        GetEnv("ZITADEL_ADMIN_ORG_ID", ""),
		JWKSURL:                GetEnv("JWKS_URL", issuer+"/oauth/v2/keys"),
		JWKSCacheFile:          GetEnv("JWKS_CACHE_FILE", ""),
		JWKSConfigMap:          GetEnv("JWKS_CONFIGMAP", "zitadel-jwks"),
		JWKSConfigMapNamespace: GetEnv("JWKS_CONFIGMAP_NAMESPACE", "gateway"),
		IssuerDialAddr:         GetEnv("ISSUER_DIAL_ADDR", ""),
		RoutesNamespace:        GetEnv("ROUTES_NAMESPACE", "gateway"),
		UsageURL:               GetEnv("USAGE_URL", ""),
		UsageMaxPending:        maxPending,
		KafkaBrokers:           splitList(GetEnv("KAFKA_BROKERS", "")),
		TenantStates:           GetEnv("TENANT_STATES_TOPIC", "tenant-states"),
		KafkaUsername:          GetEnv("KAFKA_USERNAME", ""),
		KafkaPassword:          GetEnv("KAFKA_PASSWORD", ""),
		KafkaCAFile:            GetEnv("KAFKA_CA_FILE", ""),
	}
}

func (c Config) Validate() error {
	for _, setting := range [][2]string{{"ISSUER", c.Issuer}, {"AUDIENCE", c.Audience}, {"ZITADEL_ADMIN_ORG_ID", c.ZitadelAdminOrg}} {
		if setting[1] == "" {
			return fmt.Errorf("%s is required", setting[0])
		}
	}
	if len(c.KafkaBrokers) == 0 {
		return errors.New("KAFKA_BROKERS is required: suspended tenants are rejected from the tenant-states topic")
	}
	if c.UsageURL != "" && c.UsageMaxPending <= 0 {
		return errors.New("USAGE_MAX_PENDING must be a positive integer")
	}
	return nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
