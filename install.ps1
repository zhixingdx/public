# 用法为 .\install.ps1 [-Version v0.3.0]，默认选择最新稳定版。
[CmdletBinding()]
param([string]$Version = 'latest')

$ErrorActionPreference = 'Stop'
if ([Environment]::OSVersion.Platform -ne [PlatformID]::Win32NT) { throw 'Linux 和 macOS 请使用 install.sh' }
$Arch = switch ([Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString()) {
    'X64'   { 'amd64' }
    'Arm64' { 'arm64' }
    default { throw '不支持当前 CPU 架构' }
}
Add-Type -AssemblyName System.Net.Http
Add-Type -AssemblyName System.IO.Compression.FileSystem
$Base = 'https://github.com/zhixingdx/public/releases'
$Handler = [Net.Http.HttpClientHandler]::new()
$Handler.AllowAutoRedirect = $false
$Client = [Net.Http.HttpClient]::new($Handler)
$Client.Timeout = [TimeSpan]::FromMinutes(5)
$Client.DefaultRequestHeaders.UserAgent.ParseAdd('pivot-dev-installer/1.0')
$HeadersOnly = [Net.Http.HttpCompletionOption]::ResponseHeadersRead

# 仅允许一次到 GitHub 发布附件服务的 HTTPS 跳转，不从响应中取得文件名。
function Receive-PivotAsset([string]$Name) {
    $Response = $Client.GetAsync("$Base/download/$Version/$Name", $HeadersOnly).GetAwaiter().GetResult()
    try {
        if ([int]$Response.StatusCode -eq 302) {
            $Location = $Response.Headers.Location
            if (!$Location.IsAbsoluteUri -or $Location.Scheme -ne 'https' -or !$Location.IsDefaultPort -or
                $Location.UserInfo -or $Location.Host -notin @('release-assets.githubusercontent.com','objects.githubusercontent.com')) {
                throw '附件跳转目标不合法'
            }
            $Response.Dispose()
            $Response = $Client.GetAsync($Location, $HeadersOnly).GetAwaiter().GetResult()
        }
        if ([int]$Response.StatusCode -ne 200) { throw "下载 $Name 失败" }
        $Output = [IO.File]::Open((Join-Path $Work $Name), [IO.FileMode]::CreateNew, [IO.FileAccess]::Write)
        try { $Response.Content.CopyToAsync($Output).GetAwaiter().GetResult() } finally { $Output.Dispose() }
    } finally { $Response.Dispose() }
}

$Work = $null
try {
    if ($Version -ceq 'latest') {
        $Response = $Client.GetAsync("$Base/latest", $HeadersOnly).GetAwaiter().GetResult()
        try {
            $Url = $Response.Headers.Location.AbsoluteUri
            if ([int]$Response.StatusCode -ne 302 -or !$Url.StartsWith("$Base/tag/", [StringComparison]::Ordinal)) {
                throw '无法确定最新稳定版'
            }
            $Version = $Url.Substring("$Base/tag/".Length)
            if ($Version.Contains('-')) { throw '最新版本不是稳定版' }
        } finally { $Response.Dispose() }
    }
    if ($Version -cnotmatch '\Av[01]\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.[1-9][0-9]*)?\z') {
        throw '请指定完整版本'
    }
    $Asset = "pivot-dev_${Version}_windows_${Arch}.zip"
    $Local = [Environment]::GetFolderPath([Environment+SpecialFolder]::LocalApplicationData)
    if (![IO.Path]::IsPathRooted($Local)) { throw '无法确认用户目录' }
    $Dest = Join-Path $Local 'Pivot'
    foreach ($Dir in @($Dest, (Join-Path $Dest 'bin'))) {
        $Folder = [IO.Directory]::CreateDirectory($Dir)
        if ($Folder.Attributes -band [IO.FileAttributes]::ReparsePoint) { throw '安装目录不能是链接' }
    }
    $Dest = Join-Path $Dest 'bin'
    $Target = Join-Path $Dest 'pivot-dev.exe'
    if (Test-Path -LiteralPath $Target) {
        $Old = Get-Item -LiteralPath $Target -Force
        if ($Old.PSIsContainer -or ($Old.Attributes -band [IO.FileAttributes]::ReparsePoint)) { throw '安装目标必须是普通文件' }
    }
    $Temp = Join-Path $Dest ([guid]::NewGuid().ToString())
    $Work = (New-Item -ItemType Directory -Path $Temp).FullName
    Receive-PivotAsset 'SHA256SUMS'
    $Exact = [regex]::Escape($Asset)
    $Rows = @(Get-Content -LiteralPath (Join-Path $Work 'SHA256SUMS') | Where-Object { $_ -cmatch "\s$Exact\s*\z" })
    if ($Rows.Count -ne 1) { throw '校验清单缺少唯一的当前平台附件' }
    $Line = [regex]::Match($Rows[0], "\A([a-f0-9]{64})  $Exact\z")
    if (!$Line.Success) { throw '校验清单格式不符' }
    Receive-PivotAsset $Asset
    $Path = Join-Path $Work $Asset
    if ((Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash -ne $Line.Groups[1].Value) { throw '安装包 SHA-256 不匹配' }

    $Exe = Join-Path $Work 'pivot-dev.exe'
    $Zip = [IO.Compression.ZipFile]::OpenRead($Path)
    try {
        if ($Zip.Entries.Count -ne 1 -or $Zip.Entries[0].FullName -cne 'pivot-dev.exe') { throw '安装包条目不符' }
        [IO.Compression.ZipFileExtensions]::ExtractToFile($Zip.Entries[0], $Exe, $false)
    } finally { $Zip.Dispose() }
    $Info = @(& $Exe version)
    if ($LASTEXITCODE -ne 0 -or $Info.Count -ne 3 -or $Info[0] -cne "pivot-dev $Version" -or
        $Info[1] -cnotmatch '\Apublic [a-f0-9]{40}\z' -or $Info[2] -cne "SDK $Version") {
        throw '程序或 SDK 版本与请求不符'
    }
    if ([IO.File]::Exists($Target)) {
        [IO.File]::Replace($Exe, $Target, (Join-Path $Work 'previous.exe'))
    } else {
        [IO.File]::Move($Exe, $Target)
    }
    Write-Output "已安装 pivot-dev $Version 到 $Target"
} finally {
    $Client.Dispose()
    if ($Work) { Remove-Item -LiteralPath $Work -Recurse -Force }
}
