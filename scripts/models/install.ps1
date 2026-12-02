<#
.SYNOPSIS
  下载并校验本地模型运行所需的文件：llama.cpp 运行时和 GGUF 模型。可以重复执行。

.DESCRIPTION
  读取同目录下的 manifest.json，把每一项下载到项目目录内的指定位置：
  - 已存在且 SHA-256 一致的文件直接跳过；
  - 下载中断后重新运行，会从断点继续；
  - 校验不通过的文件会被删除，脚本报错退出。
#>
[CmdletBinding()]
param(
  [string]$Manifest = (Join-Path $PSScriptRoot 'manifest.json')
)

$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$runtimeDir = Join-Path $root 'runtime'
$cacheDir = Join-Path $runtimeDir '.downloads'
New-Item -ItemType Directory -Force $cacheDir | Out-Null

function Get-Sha256([string]$Path) {
  (Get-FileHash -Path $Path -Algorithm SHA256).Hash.ToLowerInvariant()
}

function Invoke-Download([string]$Url, [string]$OutFile) {
  # -C - 断点续传；--retry 应对网络抖动；--fail 让 HTTP 错误返回非零退出码
  curl.exe -sS -L --fail --retry 5 --retry-delay 3 -C - -o $OutFile $Url
  if ($LASTEXITCODE -ne 0) { throw "下载失败（curl 退出码 $LASTEXITCODE）：$Url" }
}

$artifacts = (Get-Content -Raw -Encoding UTF8 $Manifest | ConvertFrom-Json).artifacts
foreach ($a in $artifacts) {
  $dest = [IO.Path]::GetFullPath((Join-Path $root $a.dest))

  if ($a.kind -eq 'file') {
    if ((Test-Path $dest) -and ((Get-Sha256 $dest) -eq $a.sha256)) {
      Write-Host "[跳过] $($a.name)：已存在且校验一致"
      continue
    }
    New-Item -ItemType Directory -Force (Split-Path $dest) | Out-Null
    $partial = "$dest.partial"
    # 上次可能已下载完整但没来得及改名，校验通过就直接用
    if (-not ((Test-Path $partial) -and ((Get-Sha256 $partial) -eq $a.sha256))) {
      Write-Host "[下载] $($a.name)"
      Invoke-Download $a.url $partial
      $sha = Get-Sha256 $partial
      if ($sha -ne $a.sha256) {
        Remove-Item $partial -Force
        throw "校验失败：$($a.name)，期望 $($a.sha256)，实际 $sha"
      }
    }
    Move-Item -Force $partial $dest
  }
  elseif ($a.kind -eq 'zip') {
    $marker = Join-Path $dest '.sha256'
    if ((Test-Path $marker) -and ((Get-Content -Raw $marker).Trim() -eq $a.sha256)) {
      Write-Host "[跳过] $($a.name)：已解压且校验一致"
      continue
    }
    $zip = Join-Path $cacheDir ([IO.Path]::GetFileName(([Uri]$a.url).AbsolutePath))
    if (-not ((Test-Path $zip) -and ((Get-Sha256 $zip) -eq $a.sha256))) {
      Write-Host "[下载] $($a.name)"
      Invoke-Download $a.url $zip
      $sha = Get-Sha256 $zip
      if ($sha -ne $a.sha256) {
        Remove-Item $zip -Force
        throw "校验失败：$($a.name)，期望 $($a.sha256)，实际 $sha"
      }
    }
    # 只清理 runtime 目录下由本脚本管理的旧内容
    if (Test-Path $dest) {
      if (-not $dest.StartsWith($runtimeDir + '\')) { throw "拒绝清理 runtime 以外的目录：$dest" }
      Remove-Item $dest -Recurse -Force
    }
    New-Item -ItemType Directory -Force $dest | Out-Null
    tar.exe -xf $zip -C $dest
    if ($LASTEXITCODE -ne 0) { throw "解压失败：$zip" }
    Set-Content -Path $marker -Value $a.sha256 -Encoding ASCII
  }
  else {
    throw "清单中有未知的 kind：$($a.kind)"
  }
  Write-Host "[完成] $($a.name) -> $($a.dest)"
}
