package controller_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/platform-operator/api/v1alpha1"
	"github.com/maksimillian1/ha-multitenant-saas-platform/apps/platform-operator/controller"
)

func TestReadyOnEmptySpecAndOnlyOnItsOwnObject(t *testing.T) {
	if os.Getenv("KUBEBUILDER_ASSETS") == "" {
		t.Skip("KUBEBUILDER_ASSETS is not set: run setup-envtest first")
	}
	env := &envtest.Environment{
		CRDDirectoryPaths:     []string{filepath.Join("..", "..", "..", "deploy", "platform-operator", "crd")},
		ErrorIfCRDPathMissing: true,
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = env.Stop() })

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	mgr, err := ctrl.NewManager(cfg, ctrl.Options{Scheme: scheme, Metrics: metricsserver.Options{BindAddress: "0"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := (&controller.PlatformAppReconciler{Client: mgr.GetClient()}).SetupWithManager(mgr); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = mgr.Start(ctx) }()

	c, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for range 2 {
		ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{GenerateName: "app-"}}
		if err := c.Create(ctx, ns); err != nil {
			t.Fatal(err)
		}
		names = append(names, ns.Name)
	}
	if err := c.Create(ctx, &v1alpha1.PlatformApp{ObjectMeta: metav1.ObjectMeta{Namespace: names[0], Name: v1alpha1.Name}}); err != nil {
		t.Fatal(err)
	}

	deadline := time.Now().Add(30 * time.Second)
	for {
		app := &v1alpha1.PlatformApp{}
		if err := c.Get(ctx, client.ObjectKey{Namespace: names[0], Name: v1alpha1.Name}, app); err != nil {
			t.Fatal(err)
		}
		if meta.IsStatusConditionTrue(app.Status.Conditions, v1alpha1.ConditionReady) && app.Status.ObservedGeneration == app.Generation {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no Ready=True after 30 s: %+v", app.Status)
		}
		time.Sleep(200 * time.Millisecond)
	}

	others := &v1alpha1.PlatformAppList{}
	if err := c.List(ctx, others, client.InNamespace(names[1])); err != nil {
		t.Fatal(err)
	}
	if len(others.Items) != 0 {
		t.Errorf("the operator created %d PlatformApps in another namespace", len(others.Items))
	}
}
