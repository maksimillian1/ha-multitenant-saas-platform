package v1alpha1_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/yaml"

	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/platform-operator/api/v1alpha1"
)

var (
	crdFile     = filepath.Join("..", "..", "..", "..", "deploy", "platform-operator", "crd", "hamsp.io_platformapps.yaml")
	examplesDir = filepath.Join("..", "..", "..", "..", "docs", "contracts", "platform-app")
)

func newScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	s := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return s
}

func startAPIServer(t *testing.T, crd *apiextensionsv1.CustomResourceDefinition) client.Client {
	t.Helper()
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: run setup-envtest first")
	}
	env := &envtest.Environment{
		CRDInstallOptions:     envtest.CRDInstallOptions{CRDs: []*apiextensionsv1.CustomResourceDefinition{crd}},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })
	c, err := client.New(cfg, client.Options{Scheme: newScheme(t)})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func loadCRD(t *testing.T) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	raw, err := os.ReadFile(crdFile)
	if err != nil {
		t.Fatal(err)
	}
	crd := &apiextensionsv1.CustomResourceDefinition{}
	if err := yaml.Unmarshal(raw, crd); err != nil {
		t.Fatal(err)
	}
	return crd
}

func newNamespace(t *testing.T, c client.Client) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "app-"}}
	if err := c.Create(context.Background(), ns); err != nil {
		t.Fatal(err)
	}
	return ns.Name
}

func platformApp(ns, name, host string) *v1alpha1.PlatformApp {
	return &v1alpha1.PlatformApp{
		ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name},
		Spec:       v1alpha1.PlatformAppSpec{Host: host},
	}
}

var badHosts = []string{
	"CRM.example.com",
	"crm.example.com:8080",
	"*.example.com",
	"crm.example.com/x",
	"https://crm.example.com",
	"crm",
	"-crm.example.com",
	"crm..example.com",
	strings.Repeat("a", 63) + "." + strings.Repeat("b", 63) + "." + strings.Repeat("c", 63) + "." + strings.Repeat("d", 63),
}

// Verifies: platform-app-integration AC-3
func TestHostMustBeLowercaseDNSName(t *testing.T) {
	c := startAPIServer(t, loadCRD(t))
	ctx := context.Background()

	for _, host := range []string{"crm.example.com", "kantor.localhost", "a-1.b-2.example"} {
		if err := c.Create(ctx, platformApp(newNamespace(t, c), v1alpha1.Name, host)); err != nil {
			t.Errorf("host %q: %v", host, err)
		}
	}
	for _, host := range badHosts {
		err := c.Create(ctx, platformApp(newNamespace(t, c), v1alpha1.Name, host))
		if !apierrors.IsInvalid(err) {
			t.Errorf("host %q: got %v, want Invalid", host, err)
		}
	}
}

// Verifies: platform-app-integration AC-4
func TestSecondPlatformAppInNamespaceIsRejected(t *testing.T) {
	c := startAPIServer(t, loadCRD(t))
	ctx := context.Background()
	ns := newNamespace(t, c)

	if err := c.Create(ctx, platformApp(ns, v1alpha1.Name, "crm.example.com")); err != nil {
		t.Fatal(err)
	}
	if err := c.Create(ctx, platformApp(ns, "second", "other.example.com")); !apierrors.IsInvalid(err) {
		t.Errorf("a second PlatformApp with another name: got %v, want Invalid", err)
	}
	if err := c.Create(ctx, platformApp(ns, v1alpha1.Name, "other.example.com")); !apierrors.IsAlreadyExists(err) {
		t.Errorf("a second PlatformApp named app: got %v, want AlreadyExists", err)
	}
	list := &v1alpha1.PlatformAppList{}
	if err := c.List(ctx, list, client.InNamespace(ns)); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Spec.Host != "crm.example.com" {
		t.Errorf("namespace holds %d PlatformApps, want only the first one", len(list.Items))
	}
}

// Verifies: platform-app-integration T-02
func TestContractExamples(t *testing.T) {
	c := startAPIServer(t, loadCRD(t))
	ctx := context.Background()

	files, err := filepath.Glob(filepath.Join(examplesDir, "*.yaml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no examples in %s: %v", examplesDir, err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		app := &v1alpha1.PlatformApp{}
		if err := yaml.UnmarshalStrict(raw, app); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		app.Namespace = newNamespace(t, c)
		err = c.Create(ctx, app)
		switch {
		case strings.HasPrefix(name, "valid-") && err != nil:
			t.Errorf("%s is rejected: %v", name, err)
		case strings.HasPrefix(name, "invalid-") && !apierrors.IsInvalid(err):
			t.Errorf("%s: got %v, want Invalid (422)", name, err)
		case !strings.HasPrefix(name, "valid-") && !strings.HasPrefix(name, "invalid-"):
			t.Errorf("%s: an example is named valid-* or invalid-*", name)
		}
	}
}

// The rejections above come from the CRD's own rules: without them the same objects are accepted.
// Verifies: platform-app-integration T-12
func TestCRDRulesAreWhatRejects(t *testing.T) {
	crd := loadCRD(t)
	for i := range crd.Spec.Versions {
		schema := crd.Spec.Versions[i].Schema.OpenAPIV3Schema
		schema.XValidations = nil
		host := schema.Properties["spec"].Properties["host"]
		host.Pattern = ""
		host.MaxLength = nil
		schema.Properties["spec"].Properties["host"] = host
	}
	c := startAPIServer(t, crd)
	ctx := context.Background()

	for _, host := range badHosts {
		if err := c.Create(ctx, platformApp(newNamespace(t, c), v1alpha1.Name, host)); err != nil {
			t.Errorf("host %q is rejected without the rules: %v", host, err)
		}
	}
	if err := c.Create(ctx, platformApp(newNamespace(t, c), "second", "crm.example.com")); err != nil {
		t.Errorf("a PlatformApp not named app is rejected without the rules: %v", err)
	}
}
