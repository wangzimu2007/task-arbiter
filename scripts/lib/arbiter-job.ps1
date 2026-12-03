#requires -Version 5.1
<#
.SYNOPSIS
    Windows Job Object 小工具：把子进程树绑定到 job，句柄关闭时整树回收。

.DESCRIPTION
    供 arbiter-run.ps1 使用。P/Invoke 只依赖 kernel32；不修改目标进程。
    KILL_ON_JOB_CLOSE：最后一个 job 句柄关闭时，job 内所有进程被终止。

调用方
    arbiter-run.ps1；arbiter-job-selftest.ps1。

退出码
    本文件只提供函数；失败以异常返回给调用方，由调用方回退 taskkill。
#>

if (-not ('ArbiterJobNative' -as [type])) {
    Add-Type -TypeDefinition @'
using System;
using System.ComponentModel;
using System.Runtime.InteropServices;

public static class ArbiterJobNative
{
    [StructLayout(LayoutKind.Sequential)]
    public struct JOBOBJECT_BASIC_LIMIT_INFORMATION
    {
        public long PerProcessUserTimeLimit;
        public long PerJobUserTimeLimit;
        public uint LimitFlags;
        public UIntPtr MinimumWorkingSetSize;
        public UIntPtr MaximumWorkingSetSize;
        public uint ActiveProcessLimit;
        public UIntPtr Affinity;
        public uint PriorityClass;
        public uint SchedulingClass;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct IO_COUNTERS
    {
        public ulong ReadOperationCount;
        public ulong WriteOperationCount;
        public ulong OtherOperationCount;
        public ulong ReadTransferCount;
        public ulong WriteTransferCount;
        public ulong OtherTransferCount;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct JOBOBJECT_EXTENDED_LIMIT_INFORMATION
    {
        public JOBOBJECT_BASIC_LIMIT_INFORMATION BasicLimitInformation;
        public IO_COUNTERS IoInfo;
        public UIntPtr ProcessMemoryLimit;
        public UIntPtr JobMemoryLimit;
        public UIntPtr PeakProcessMemoryUsed;
        public UIntPtr PeakJobMemoryUsed;
    }

    public const int JobObjectExtendedLimitInformation = 9;
    public const uint JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE = 0x00002000;

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern IntPtr CreateJobObject(IntPtr lpJobAttributes, string lpName);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool SetInformationJobObject(IntPtr hJob, int infoClass, IntPtr info, uint infoLength);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool AssignProcessToJobObject(IntPtr hJob, IntPtr hProcess);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool CloseHandle(IntPtr hObject);


    [StructLayout(LayoutKind.Sequential, CharSet = CharSet.Unicode)]
    public struct STARTUPINFO
    {
        public int cb;
        public string lpReserved;
        public string lpDesktop;
        public string lpTitle;
        public int dwX;
        public int dwY;
        public int dwXSize;
        public int dwYSize;
        public int dwXCountChars;
        public int dwYCountChars;
        public int dwFillAttribute;
        public int dwFlags;
        public short wShowWindow;
        public short cbReserved2;
        public IntPtr lpReserved2;
        public IntPtr hStdInput;
        public IntPtr hStdOutput;
        public IntPtr hStdError;
    }

    [StructLayout(LayoutKind.Sequential)]
    public struct PROCESS_INFORMATION
    {
        public IntPtr hProcess;
        public IntPtr hThread;
        public uint dwProcessId;
        public uint dwThreadId;
    }

    public const uint CREATE_SUSPENDED = 0x00000004;

    [DllImport("kernel32.dll", CharSet = CharSet.Unicode, SetLastError = true)]
    private static extern bool CreateProcessW(string lpApplicationName, string lpCommandLine,
        IntPtr lpProcessAttributes, IntPtr lpThreadAttributes, bool bInheritHandles,
        uint dwCreationFlags, IntPtr lpEnvironment, string lpCurrentDirectory,
        ref STARTUPINFO lpStartupInfo, out PROCESS_INFORMATION lpProcessInformation);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern uint ResumeThread(IntPtr hThread);

    [DllImport("kernel32.dll", SetLastError = true)]
    private static extern bool TerminateProcess(IntPtr hProcess, uint uExitCode);

    // 启动一个 suspended 进程，先加入 job，再 resume；避免“先启动后绑定”的竞态。
    public static int StartSuspendedInJob(IntPtr job, string commandLine, string workingDirectory)
    {
        if (job == IntPtr.Zero) throw new ArgumentException("job handle is zero");
        STARTUPINFO si = new STARTUPINFO();
        si.cb = Marshal.SizeOf(typeof(STARTUPINFO));
        PROCESS_INFORMATION pi;
        bool ok = CreateProcessW(null, commandLine, IntPtr.Zero, IntPtr.Zero, true,
            CREATE_SUSPENDED, IntPtr.Zero, workingDirectory, ref si, out pi);
        if (!ok) throw new Win32Exception(Marshal.GetLastWin32Error(), "CreateProcessW failed");
        try
        {
            if (!AssignProcessToJobObject(job, pi.hProcess))
            {
                int err = Marshal.GetLastWin32Error();
                TerminateProcess(pi.hProcess, 1);
                throw new Win32Exception(err, "AssignProcessToJobObject (suspended) failed");
            }
            if (ResumeThread(pi.hThread) == 0xFFFFFFFF)
            {
                int err = Marshal.GetLastWin32Error();
                TerminateProcess(pi.hProcess, 1);
                throw new Win32Exception(err, "ResumeThread failed");
            }
            return (int)pi.dwProcessId;
        }
        finally
        {
            CloseHandle(pi.hThread);
            CloseHandle(pi.hProcess);
        }
    }

    public static IntPtr CreateKillOnCloseJob()
    {
        IntPtr job = CreateJobObject(IntPtr.Zero, null);
        if (job == IntPtr.Zero)
            throw new Win32Exception(Marshal.GetLastWin32Error(), "CreateJobObject failed");

        var info = new JOBOBJECT_EXTENDED_LIMIT_INFORMATION();
        info.BasicLimitInformation.LimitFlags = JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE;
        int len = Marshal.SizeOf(typeof(JOBOBJECT_EXTENDED_LIMIT_INFORMATION));
        IntPtr buf = Marshal.AllocHGlobal(len);
        try
        {
            Marshal.StructureToPtr(info, buf, false);
            if (!SetInformationJobObject(job, JobObjectExtendedLimitInformation, buf, (uint)len))
            {
                int err = Marshal.GetLastWin32Error();
                CloseHandle(job);
                throw new Win32Exception(err, "SetInformationJobObject failed");
            }
        }
        finally
        {
            Marshal.FreeHGlobal(buf);
        }
        return job;
    }

    public static bool AssignProcess(IntPtr job, IntPtr processHandle)
    {
        if (job == IntPtr.Zero || processHandle == IntPtr.Zero) return false;
        return AssignProcessToJobObject(job, processHandle);
    }

    public static void CloseJob(IntPtr job)
    {
        if (job != IntPtr.Zero) CloseHandle(job);
    }
}
'@
}

function New-ArbiterJob {
    [ArbiterJobNative]::CreateKillOnCloseJob()
}

function Add-ArbiterJobProcess {
    param([IntPtr]$Job, [System.Diagnostics.Process]$Process)
    if ($Job -eq [IntPtr]::Zero -or $null -eq $Process) { return $false }
    try { return [ArbiterJobNative]::AssignProcess($Job, $Process.Handle) }
    catch { return $false }
}

function Start-ArbiterJobProcess {
    param([IntPtr]$Job, [string]$Command, [string]$WorkingDirectory = '')
    if ($Job -eq [IntPtr]::Zero) { throw 'job handle 为空' }
    $cmdLine = 'cmd.exe /c ' + $Command
    return [ArbiterJobNative]::StartSuspendedInJob($Job, $cmdLine, $WorkingDirectory)
}

function Close-ArbiterJob {
    param([IntPtr]$Job)
    if ($Job -ne [IntPtr]::Zero) { [ArbiterJobNative]::CloseJob($Job) }
}
