//go:build windows

package bridge

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"
)

// 用 Job Object 把插件进程绑到 rg 上：rg 正常退出或被强杀时，Windows 会连带结束
// 插件（JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE）。否则 rg 被任务管理器强杀后，
// node 和浏览器会一直留在后台占着端口和 profile，下次启动只能靠清理残留进程兜底。
var (
	kernel32                     = syscall.NewLazyDLL("kernel32.dll")
	procCreateJobObjectW         = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJobObject  = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJobObject = kernel32.NewProc("AssignProcessToJobObject")

	jobOnce   sync.Once
	jobHandle syscall.Handle
)

const (
	jobObjectExtendedLimitInformation = 9
	jobObjectLimitKillOnJobClose      = 0x2000
)

type jobBasicLimitInformation struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobIOCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobExtendedLimitInformation struct {
	BasicLimitInformation jobBasicLimitInformation
	IoInfo                jobIOCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

// job 惰性创建 Job 对象。创建失败时返回 0，调用方直接跳过（不影响功能）。
func job() syscall.Handle {
	jobOnce.Do(func() {
		h, _, _ := procCreateJobObjectW.Call(0, 0)
		if h == 0 {
			return
		}
		var info jobExtendedLimitInformation
		info.BasicLimitInformation.LimitFlags = jobObjectLimitKillOnJobClose
		ok, _, _ := procSetInformationJobObject.Call(h, jobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
		if ok == 0 {
			syscall.CloseHandle(syscall.Handle(h))
			return
		}
		jobHandle = syscall.Handle(h)
	})
	return jobHandle
}

// assignToJob 把子进程放进 Job。失败只是退化成「rg 退出后插件可能残留」，
// 不影响启动，所以这里不返回错误。
func assignToJob(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	h := job()
	if h == 0 {
		return
	}
	// AssignProcessToJobObject 要的是进程句柄，不能直接传 pid
	const processSetQuota = 0x0100
	const processTerminate = 0x0001
	ph, err := syscall.OpenProcess(processSetQuota|processTerminate, false, uint32(cmd.Process.Pid))
	if err != nil {
		return
	}
	defer syscall.CloseHandle(ph)
	_, _, _ = procAssignProcessToJobObject.Call(uintptr(h), uintptr(ph))
}
