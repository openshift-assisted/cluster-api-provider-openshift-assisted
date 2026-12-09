package workloadclient

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

func TestGetWorkloadClusterClientIncludesCoreV1(t *testing.T) {
	kubeconfig := clientcmdapi.NewConfig()
	kubeconfig.Clusters = map[string]*clientcmdapi.Cluster{
		"test": {Server: "https://127.0.0.1:1"},
	}
	kubeconfig.AuthInfos = map[string]*clientcmdapi.AuthInfo{
		"test": {},
	}
	kubeconfig.Contexts = map[string]*clientcmdapi.Context{
		"test": {Cluster: "test", AuthInfo: "test"},
	}
	kubeconfig.CurrentContext = "test"

	kubeconfigBytes, err := clientcmd.Write(*kubeconfig)
	if err != nil {
		t.Fatalf("failed to write kubeconfig: %v", err)
	}

	client, err := NewWorkloadClusterClientGenerator().GetWorkloadClusterClient(kubeconfigBytes)
	if err != nil {
		t.Fatalf("failed to create workload cluster client: %v", err)
	}

	gvk, err := client.GroupVersionKindFor(&corev1.Node{})
	if err != nil {
		t.Fatalf("failed to get GroupVersionKind for corev1.Node: %v", err)
	}
	if gvk.Group != "" || gvk.Version != "v1" || gvk.Kind != "Node" {
		t.Fatalf("unexpected GroupVersionKind for corev1.Node: %#v", gvk)
	}
}
