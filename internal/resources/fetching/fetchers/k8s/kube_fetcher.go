// Licensed to Elasticsearch B.V. under one or more contributor
// license agreements. See the NOTICE file distributed with
// this work for additional information regarding copyright
// ownership. Elasticsearch B.V. licenses this file to you under
// the Apache License, Version 2.0 (the "License"); you may
// not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing,
// software distributed under the License is distributed on an
// "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY
// KIND, either express or implied.  See the License for the
// specific language governing permissions and limitations
// under the License.

package fetchers

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/elastic/beats/v7/pkg/autodiscover/kubernetes"
	"k8s.io/apimachinery/pkg/runtime"
	k8s "k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/elastic/cloudbeat/internal/infra/clog"
	"github.com/elastic/cloudbeat/internal/resources/fetching"
	"github.com/elastic/cloudbeat/internal/resources/fetching/cycle"
)

const (
	allNamespaces = "" // The Kube API treats this as "all namespaces"
)

var (
	// vanillaClusterResources represents those resources that are required for a vanilla
	// Kubernetes cluster.
	vanillaClusterResources = []requiredResource{
		{
			&kubernetes.Pod{},
			allNamespaces,
		},
		{
			&kubernetes.Role{},
			allNamespaces,
		},
		{
			&kubernetes.RoleBinding{},
			allNamespaces,
		},
		{
			&kubernetes.ClusterRole{},
			allNamespaces,
		},
		{
			&kubernetes.ClusterRoleBinding{},
			allNamespaces,
		},
		{
			&kubernetes.ServiceAccount{},
			allNamespaces,
		},
		{
			&kubernetes.Node{},
			allNamespaces,
		},
		// TODO(yashtewari): Problem: github.com/elastic/beats/vendor/k8s.io/apimachinery/pkg/api/errors/errors.go#401
		// > "the server could not find the requested resource"
		// {
		// 	&kubernetes.NetworkPolicy{},
		// 	allNamespaces,
		// },
	}
)

type requiredResource struct {
	resource  kubernetes.Resource
	namespace string
}

type KubeFetcher struct {
	log         *clog.Logger
	resourceCh  chan fetching.ResourceInfo
	watchers    []kubernetes.Watcher
	k8sProvider k8s.Interface
	// pending holds the resources whose watcher is not set up yet. It is retried
	// on every Fetch until all of them are set up.
	pending []requiredResource
}

type KubeApiFetcherConfig struct {
	fetching.BaseFetcherConfig
	Interval   time.Duration `config:"interval"`
	KubeConfig string        `config:"kubeconfig"`
}

func NewKubeFetcher(log *clog.Logger, ch chan fetching.ResourceInfo, provider k8s.Interface) *KubeFetcher {
	return &KubeFetcher{
		log:         log,
		resourceCh:  ch,
		watchers:    make([]kubernetes.Watcher, 0),
		pending:     vanillaClusterResources,
		k8sProvider: provider,
	}
}

func (f *KubeFetcher) initWatcher(client k8s.Interface, r requiredResource) error {
	interval := time.Duration(time.Duration.Seconds(30)) // todo: hard coded - need to get from config

	watcher, err := kubernetes.NewWatcher(client, r.resource, kubernetes.WatchOptions{
		SyncTimeout: interval,
		Namespace:   r.namespace,
	}, nil, f.log.Logger)
	if err != nil {
		return fmt.Errorf("could not create watcher: %w", err)
	}

	// TODO(yashtewari): it appears that Start never returns in case of certain failures, for example
	// if the configured Client's Role does not have the necessary permissions to list the Resource
	// being watched. This needs to be handled.
	//
	// When such a failure happens, cloudbeat won't shut down gracefully, i.e. Stop will not work. This
	// happens due to a context.TODO present in the libbeat dependency. It needs to accept context
	// from the caller instead.
	if err := watcher.Start(); err != nil {
		return fmt.Errorf("could not start watcher: %w", err)
	}

	f.watchers = append(f.watchers, watcher)

	return nil
}

// initWatchers sets up the watchers of the pending resources. A failure to set up
// the watcher of one resource does not prevent the others from being set up, and
// the failed resources stay pending so they are retried on the next call.
func (f *KubeFetcher) initWatchers() error {
	f.log.Info("init k8s watchers")

	var errs []error
	var failed []requiredResource
	for _, r := range f.pending {
		if err := f.initWatcher(f.k8sProvider, r); err != nil {
			failed = append(failed, r)
			errs = append(errs, fmt.Errorf("resource %T: %w", r.resource, err))
		}
	}
	f.pending = failed

	f.log.Info("Kubernetes Watchers initiated")

	return errors.Join(errs...)
}

func (f *KubeFetcher) Fetch(_ context.Context, cycleMetadata cycle.Metadata) error {
	f.log.Debug("Starting KubeFetcher.Fetch")

	if len(f.pending) > 0 {
		if err := f.initWatchers(); err != nil {
			// Report the failure to the caller only when no watcher is running at all.
			// Otherwise the working watchers still produce data for this cycle.
			if len(f.watchers) == 0 {
				return fmt.Errorf("could not initate Kubernetes watchers: %w", err)
			}
			f.log.Errorf("could not initiate some Kubernetes watchers, will retry: %v", err)
		}
	}

	getKubeData(f.log, f.watchers, f.resourceCh, cycleMetadata)
	return nil
}

func (f *KubeFetcher) Stop() {
	for _, watcher := range f.watchers {
		watcher.Stop()
	}
}

// addTypeInformationToKubeResource adds TypeMeta information to a kubernetes.Resource based upon the loaded scheme.Scheme
// inspired by: https://github.com/kubernetes/cli-runtime/blob/v0.19.2/pkg/printers/typesetter.go#L41
func addTypeInformationToKubeResource(resource kubernetes.Resource) error {
	groupVersionKinds, _, err := scheme.Scheme.ObjectKinds(resource)
	if err != nil {
		return fmt.Errorf("missing apiVersion or kind and cannot assign it; %w", err)
	}

	for _, groupVersionKind := range groupVersionKinds {
		if len(groupVersionKind.Kind) == 0 {
			continue
		}
		if len(groupVersionKind.Version) == 0 || groupVersionKind.Version == runtime.APIVersionInternal {
			continue
		}
		resource.GetObjectKind().SetGroupVersionKind(groupVersionKind)
		break
	}

	return nil
}
