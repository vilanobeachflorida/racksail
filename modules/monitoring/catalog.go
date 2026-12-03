package monitoring

import (
	"slices"
	"strings"

	"github.com/vilanobeachflorida/racksail/internal/lazyregexp"
)

// The metrics the module records itself, by name. Each series of a metric
// is about a target: nothing for the server as a whole, a disk, a mount
// point or a network interface for the server's parts, a resource's ID for
// what runs for it, or a check's ID. Modules' own metrics come through
// monitoring.targets under their racksail_ names.

// Units of metrics.
const (
	UnitPercent  = "percent"
	UnitBytes    = "bytes"
	UnitBytesSec = "bytes_per_second"
	UnitPerSec   = "per_second"
	UnitCount    = "count"
	UnitMillis   = "milliseconds"
	UnitSeconds  = "seconds"
	UnitLoad     = "load"
)

// Target kinds of metrics: what their series are about.
const (
	OfServer    = "server"
	OfDisk      = "disk"
	OfMount     = "mount"
	OfInterface = "interface"
	OfResource  = "resource"
	OfCheck     = "check"
)

// MetricInfo describes a metric the module records.
type MetricInfo struct {
	Name        string `json:"name" doc:"The metric's name" example:"system.cpu"`
	Unit        string `json:"unit" enum:"percent,bytes,bytes_per_second,per_second,count,milliseconds,seconds,load" doc:"What its values count"`
	Of          string `json:"of" enum:"server,disk,mount,interface,resource,check" doc:"What its series are about: the server, a disk, a mount point, a network interface, a resource or a check"`
	Description string `json:"description" doc:"What it measures, in English"`
}

// Metric names.
const (
	MetricCPU            = "system.cpu"
	MetricLoad           = "system.load"
	MetricMemory         = "system.memory"
	MetricMemoryPercent  = "system.memory.percent"
	MetricSwap           = "system.swap"
	MetricPressureCPU    = "system.pressure.cpu"
	MetricPressureMemory = "system.pressure.memory"
	MetricPressureIO     = "system.pressure.io"
	MetricDiskRead       = "system.disk.read"
	MetricDiskWrite      = "system.disk.write"
	MetricNetRx          = "system.net.rx"
	MetricNetTx          = "system.net.tx"
	MetricFSUsed         = "system.fs.used"
	MetricFSPercent      = "system.fs.percent"
	MetricFSInodes       = "system.fs.inodes"

	MetricResCPU            = "resource.cpu"
	MetricResMemory         = "resource.memory"
	MetricResRead           = "resource.io.read"
	MetricResWrite          = "resource.io.write"
	MetricResTasks          = "resource.tasks"
	MetricResPressureCPU    = "resource.pressure.cpu"
	MetricResPressureMemory = "resource.pressure.memory"
	MetricResPressureIO     = "resource.pressure.io"

	MetricRequests  = "edge.requests"
	MetricBandwidth = "edge.bandwidth"
	MetricErrors    = "edge.errors"
	MetricLatency   = "edge.latency"

	MetricCheckUp      = "check.up"
	MetricCheckLatency = "check.latency"
)

// Metrics lists every metric the module records itself.
var Metrics = []MetricInfo{
	{MetricCPU, UnitPercent, OfServer, "The share of the server's CPU time spent working"},
	{MetricLoad, UnitLoad, OfServer, "The run queue averaged over a minute"},
	{MetricMemory, UnitBytes, OfServer, "Memory in use that can't be reclaimed"},
	{MetricMemoryPercent, UnitPercent, OfServer, "The share of memory in use"},
	{MetricSwap, UnitBytes, OfServer, "Swap in use"},
	{MetricPressureCPU, UnitPercent, OfServer, "The share of time some tasks waited for a CPU, over the last minute"},
	{MetricPressureMemory, UnitPercent, OfServer, "The share of time some tasks waited for memory, over the last minute"},
	{MetricPressureIO, UnitPercent, OfServer, "The share of time some tasks waited for disks, over the last minute"},
	{MetricDiskRead, UnitBytesSec, OfDisk, "What a disk reads"},
	{MetricDiskWrite, UnitBytesSec, OfDisk, "What a disk writes"},
	{MetricNetRx, UnitBytesSec, OfInterface, "What a network interface receives"},
	{MetricNetTx, UnitBytesSec, OfInterface, "What a network interface sends"},
	{MetricFSUsed, UnitBytes, OfMount, "Space in use on a filesystem"},
	{MetricFSPercent, UnitPercent, OfMount, "The share of a filesystem's space in use"},
	{MetricFSInodes, UnitPercent, OfMount, "The share of a filesystem's inodes in use"},
	{MetricResCPU, UnitPercent, OfResource, "CPU time what runs for a resource takes, in percent of one CPU"},
	{MetricResMemory, UnitBytes, OfResource, "Memory what runs for a resource uses"},
	{MetricResRead, UnitBytesSec, OfResource, "What a resource's processes read from disk"},
	{MetricResWrite, UnitBytesSec, OfResource, "What a resource's processes write to disk"},
	{MetricResTasks, UnitCount, OfResource, "Processes and threads a resource runs"},
	{MetricResPressureCPU, UnitPercent, OfResource, "The share of time some of a resource's tasks waited for a CPU, over the last minute"},
	{MetricResPressureMemory, UnitPercent, OfResource, "The share of time some of a resource's tasks waited for memory, over the last minute"},
	{MetricResPressureIO, UnitPercent, OfResource, "The share of time some of a resource's tasks waited for disks, over the last minute"},
	{MetricRequests, UnitPerSec, OfResource, "Requests the edge answered for a site or app"},
	{MetricBandwidth, UnitBytesSec, OfResource, "What the edge sent for a site or app"},
	{MetricErrors, UnitCount, OfResource, "Answers with a server error, 500 or more, in a minute"},
	{MetricLatency, UnitMillis, OfResource, "How long answers took on average"},
	{MetricCheckUp, UnitPercent, OfCheck, "Whether a check passed, as 100 or 0"},
	{MetricCheckLatency, UnitMillis, OfCheck, "How long a check's answer took"},
}

// moduleMetric matches the names of modules' own metrics.
var moduleMetric = lazyregexp.New(`^racksail_[a-z][a-z0-9_]*$`)

// metricInfo returns what the module knows of a metric: one of its own, or
// a module's, which is about a resource or the server.
func metricInfo(name string) (MetricInfo, bool) {
	if i := slices.IndexFunc(Metrics, func(m MetricInfo) bool { return m.Name == name }); i >= 0 {
		return Metrics[i], true
	}
	if moduleMetric.MatchString(name) && len(name) <= 128 {
		unit := UnitCount
		switch {
		case strings.HasSuffix(name, "_bytes"):
			unit = UnitBytes
		case strings.HasSuffix(name, "_seconds"):
			unit = UnitSeconds
		case strings.HasSuffix(name, "_total"):
			unit = UnitPerSec
		}
		return MetricInfo{Name: name, Unit: unit, Of: OfResource, Description: "A module's own metric"}, true
	}
	return MetricInfo{}, false
}

// serverMetric reports whether a metric's series are the server's own,
// which only those who may see the server's metrics read.
func serverMetric(name string) bool {
	return strings.HasPrefix(name, "system.")
}
