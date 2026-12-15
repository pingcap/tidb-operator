// Copyright 2024 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package state defines the capabilities of a controller's per-reconcile state.
//
// A plain name (Object) grants read access. WObject grants write access and
// RWObject embeds both. These names describe the available methods. A getter
// may return a shared pointer, so the naming convention does not enforce
// immutability. Each controller composes its State interface from these
// capabilities. Use RW interfaces for values the controller reads and writes.
//
// ScopedObject adds Scope to Object so generic tasks can infer the component
// type from their argument. WithScope supplies the method even before the
// object has been loaded.
//
// Use the plain interface in a consumer and the With name when embedding a
// reusable implementation in a struct. In particular, embedding FeatureGates
// directly would introduce a field named FeatureGates that hides the promoted
// FeatureGates method. The WithFeatureGates alias gives the field a distinct
// name while preserving the interface and method set.
//
//	type controllerState struct {
//	    state.WithScope[scope.PD]
//	    state.WithFeatureGates
//	    // Other fields provide Object and Cluster.
//	}
//
// Initialize the embedded field with s.WithFeatureGates = state.NewFeatureGates(s).
// Callers can then use s.FeatureGates(). WithPDClient follows the same convention.
//
// Store groups related metrics under a single read interface and WStore
// groups their setters. The revision task writes its result through WRevision.
// Status tasks read it through Revision before persisting the group status.
// WPod.DeletePod records a successful deletion while the pod is terminating.
//
// Tasks in controllers/common use a state interface directly when one
// capability is enough. A combination used by a single task stays private
// and follows the task name, for example taskContextObjectState for
// TaskContextObject. Shared combinations such as InstanceStatusUpdater and
// GroupStatusUpdater are exported. Each task can use a subset of their methods.
package state
