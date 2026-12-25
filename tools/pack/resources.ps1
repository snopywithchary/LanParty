# The caller passes only fresh private staging copies. No code from the
# executable is loaded when reading its resource table as a data file.
$ErrorActionPreference = 'Stop'
$entries = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String([Console]::In.ReadToEnd())) | ConvertFrom-Json
Add-Type -Namespace Tongpin -Name Resources -MemberDefinition @'
[DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
public static extern IntPtr BeginUpdateResource(string path, bool deleteExisting);
[DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
public static extern bool UpdateResource(IntPtr handle, IntPtr type, IntPtr id, ushort language, byte[] bytes, uint length);
[DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
public static extern bool EndUpdateResource(IntPtr handle, bool discard);
[DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
public static extern IntPtr LoadLibraryEx(string path, IntPtr file, uint flags);
[DllImport("kernel32.dll", SetLastError=true)]
public static extern bool FreeLibrary(IntPtr module);
[DllImport("kernel32.dll", CharSet=CharSet.Unicode, SetLastError=true)]
public static extern IntPtr FindResourceEx(IntPtr module, IntPtr type, IntPtr id, ushort language);
[DllImport("kernel32.dll", SetLastError=true)]
public static extern uint SizeofResource(IntPtr module, IntPtr info);
[DllImport("kernel32.dll", SetLastError=true)]
public static extern IntPtr LoadResource(IntPtr module, IntPtr info);
[DllImport("kernel32.dll", SetLastError=true)]
public static extern IntPtr LockResource(IntPtr data);
'@

foreach ($entry in $entries) {
    $file = Get-Item -LiteralPath $entry.path
    if ($file.LinkType -or $file.PSIsContainer) { throw '拒绝修改重定向的程序文件' }
    if ($entry.certificate -or (Get-AuthenticodeSignature -LiteralPath $file.FullName).Status -ne 'NotSigned') {
        continue
    }
    $handle = [Tongpin.Resources]::BeginUpdateResource($file.FullName, $false)
    if ($handle -eq [IntPtr]::Zero) { throw [ComponentModel.Win32Exception]::new() }
    $discard = $true
    try {
        foreach ($item in $entry.resources) {
            $bytes = [Convert]::FromBase64String($item.data)
            if (-not [Tongpin.Resources]::UpdateResource($handle, $item.type, $item.id, 2052, $bytes, $bytes.Length)) {
                throw [ComponentModel.Win32Exception]::new()
            }
        }
        $discard = $false
    } finally {
        if (-not [Tongpin.Resources]::EndUpdateResource($handle, $discard)) {
            throw [ComponentModel.Win32Exception]::new()
        }
    }
    $module = [Tongpin.Resources]::LoadLibraryEx($file.FullName, [IntPtr]::Zero, 2)
    if ($module -eq [IntPtr]::Zero) { throw [ComponentModel.Win32Exception]::new() }
    try {
        foreach ($item in $entry.resources) {
            $info = [Tongpin.Resources]::FindResourceEx($module, $item.type, $item.id, 2052)
            $size = [Tongpin.Resources]::SizeofResource($module, $info)
            $data = [Tongpin.Resources]::LoadResource($module, $info)
            $ptr = [Tongpin.Resources]::LockResource($data)
            if ($size -eq 0 -or $ptr -eq [IntPtr]::Zero) { throw '无法回读 Windows 资源' }
            $bytes = [byte[]]::new($size)
            [Runtime.InteropServices.Marshal]::Copy($ptr, $bytes, 0, $size)
            if ([Convert]::ToBase64String($bytes) -cne $item.data) { throw 'Windows 资源回读校验失败' }
        }
    } finally {
        [void][Tongpin.Resources]::FreeLibrary($module)
    }
    $info = [Diagnostics.FileVersionInfo]::GetVersionInfo($file.FullName)
    if ($info.FileVersion -ne $entry.version -or $info.ProductVersion -ne $entry.version -or $info.OriginalFilename -ne $file.Name) {
        throw "Windows 版本信息校验失败 $($file.Name)"
    }
}
