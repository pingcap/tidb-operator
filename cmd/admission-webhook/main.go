// Copyright 2019 PingCAP, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// See the License for the specific language governing permissions and
// limitations under the License.

package main

import (
	"flag"
	"os"
	"runtime"
	"time"

	"github.com/openshift/generic-admission-server/pkg/apiserver"
	"github.com/openshift/generic-admission-server/pkg/cmd/server"
	genericapiserver "k8s.io/apiserver/pkg/server"
	"k8s.io/component-base/logs"
	"k8s.io/klog/v2"

	"github.com/pingcap/tidb-operator/pkg/features"
	"github.com/pingcap/tidb-operator/pkg/version"
	"github.com/pingcap/tidb-operator/pkg/webhook/hypervptp"
	"github.com/pingcap/tidb-operator/pkg/webhook/statefulset"
	"github.com/pingcap/tidb-operator/pkg/webhook/strategy"

	// Enable FIPS when necessary
	_ "github.com/pingcap/tidb-operator/pkg/fips"
)

var (
	azureHyperVPTP bool
	printVersion   bool
)

func init() {
	klog.InitFlags(nil)
	flag.CommandLine.Init(os.Args[0], flag.ContinueOnError)
	// Define the flag "secure-port" to avoid the `flag.Parse()` reporting error
	// TODO: remove this flag after we don't use the lib "github.com/openshift/generic-admission-server"
	flag.Int("secure-port", 6443, "The port on which to serve HTTPS with authentication and authorization. If 0, don't serve HTTPS at all.")
	flag.BoolVar(&azureHyperVPTP, "azure-hyperv-ptp", false, "Enable the Hyper-V PTP Pod creation endpoint")
	flag.BoolVar(&printVersion, "V", false, "Show version and quit")
	flag.BoolVar(&printVersion, "version", false, "Show version and quit")
	// Keep accepting the legacy flags used by older deployments.
	flag.String("extraServiceAccounts", "", "comma-separated, extra Service Accounts the Webhook should control. The full pattern for each common service account is system:serviceaccount:<namespace>:<serviceaccount-name>")
	flag.Duration("min-resync-duration", 12*time.Hour, "The resync period in reflectors will be random between MinResyncPeriod and 2*MinResyncPeriod.")
	features.DefaultFeatureGate.AddFlag(flag.CommandLine)
}

func main() {
	flag.Parse()

	logs.InitLogs()
	defer logs.FlushLogs()

	if printVersion {
		version.PrintVersionInfo()
		os.Exit(0)
	}
	version.LogVersionInfo()

	flag.CommandLine.VisitAll(func(flag *flag.Flag) {
		klog.V(1).Infof("FLAG: --%s=%q", flag.Name, flag.Value)
	})

	if os.Getenv("NAMESPACE") == "" {
		klog.Fatal("ENV NAMESPACE should be set.")
	}
	if os.Getenv("GOMAXPROCS") == "" {
		runtime.GOMAXPROCS(runtime.NumCPU())
	}

	hooks := []apiserver.AdmissionHook{
		statefulset.NewStatefulSetAdmissionControl(),
		strategy.NewStrategyAdmissionHook(&strategy.Registry),
	}
	if azureHyperVPTP {
		hooks = append(hooks, hypervptp.Hook{})
	}

	stopCh := genericapiserver.SetupSignalHandler()
	cmd := server.NewCommandStartAdmissionServer(os.Stdout, os.Stderr, stopCh, hooks...)
	cmd.Flags().AddGoFlagSet(flag.CommandLine)
	if err := cmd.Execute(); err != nil {
		klog.Fatal(err)
	}
}
