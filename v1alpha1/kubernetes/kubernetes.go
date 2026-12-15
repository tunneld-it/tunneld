// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

// Package kubernetes is the pod this process runs in, as the kubelet tells
// every container in one, ephemeral or not.
package kubernetes

import (
	"io"
	"os"

	v1 "github.com/tunneld-it/tunneld/v1"
)

// TokenPath is where the kubelet mounts a pod's service account token,
// unless the pod opts out (automountServiceAccountToken: false). An ephemeral
// container (kubectl debug) never gets it.
const TokenPath = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// Kubernetes is the pod this process runs in.
//
// Pod is whether it runs in a pod's container at all, which the kubelet says
// in the environment of every one. ServiceAccount is whether the pod's
// service account token is mounted, asked of the file and never read: it is a
// credential, and no variable says it. ServiceLinks is whether the pod has
// service links (enableServiceLinks), the kubernetes service's among them.
// Piped is whether stdin is kubectl debug -i's (or a container's stdin:
// true): a pipe, in a pod. Without it stdin is /dev/null, and with -t it is
// a terminal.
type Kubernetes interface {
	Pod() bool
	ServiceAccount() bool
	ServiceLinks() bool
	Piped(stdin io.Reader) bool
}

// Option configures a KubernetesImpl at construction.
type Option = v1.Option[*KubernetesImpl]

// WithToken replaces where the service account token is looked for: a
// temporary file in a test.
func WithToken(path string) Option { return func(k *KubernetesImpl) { k.token = path } }

// KubernetesImpl is the default: this process's environment and files.
type KubernetesImpl struct {
	token string
}

var _ Kubernetes = (*KubernetesImpl)(nil)

// New returns a KubernetesImpl configured by opts, looking for the token at
// TokenPath.
func New(opts ...Option) *KubernetesImpl {
	return v1.Apply(&KubernetesImpl{token: TokenPath}, opts...)
}

// Pod implements Kubernetes.
func (k *KubernetesImpl) Pod() bool { return set("KUBERNETES_SERVICE_HOST", "KUBERNETES_SERVICE_PORT") }

// ServiceAccount implements Kubernetes.
func (k *KubernetesImpl) ServiceAccount() bool {
	info, err := os.Stat(k.token)
	return err == nil && !info.IsDir()
}

// ServiceLinks implements Kubernetes.
func (k *KubernetesImpl) ServiceLinks() bool {
	return set("KUBERNETES_PORT_443_TCP_ADDR", "KUBERNETES_PORT_443_TCP_PORT")
}

// Piped implements Kubernetes.
func (k *KubernetesImpl) Piped(stdin io.Reader) bool {
	if !k.Pod() {
		return false
	}
	f, ok := stdin.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()
	return err == nil && info.Mode()&os.ModeNamedPipe != 0
}

// set is whether every one of names is set, not empty.
func set(names ...string) bool {
	for _, name := range names {
		if os.Getenv(name) == "" {
			return false
		}
	}
	return true
}
