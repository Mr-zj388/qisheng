<#
.SYNOPSIS
  本地向量化模型（BGE-M3）和重排模型（bge-reranker-v2-m3）的冒烟测试，同时实测显存占用和速度。

.DESCRIPTION
  依次启动两个 llama-server 进程并检查：
  - 向量维度为 1024，向量已归一化；
  - 语义相近的句子（包括中英文之间）相似度高于无关句子；
  - 重排时最相关的文档排在第一。
  同时记录每个模型加载后的显存增量，以及批量向量化和重排的耗时。测试结束后关闭进程。
#>
[CmdletBinding()]
param(
  [string]$LlamaDir = 'runtime\llama.cpp\b12916-vulkan',
  [int]$EmbedPort = 18081,
  [int]$RerankPort = 18082
)

$root = (Resolve-Path (Join-Path $PSScriptRoot '..\..')).Path
$server = Join-Path $root (Join-Path $LlamaDir 'llama-server.exe')
$embedModel = Join-Path $root 'models\bge-m3\bge-m3-Q8_0.gguf'
$rerankModel = Join-Path $root 'models\bge-reranker-v2-m3\bge-reranker-v2-m3-Q8_0.gguf'
$logDir = Join-Path $root 'runtime\logs'
New-Item -ItemType Directory -Force $logDir | Out-Null
foreach ($f in @($server, $embedModel, $rerankModel)) {
  if (-not (Test-Path $f)) { throw "缺少文件：$f，请先运行 install.ps1" }
}

function Get-VramUsedMiB {
  [int]((nvidia-smi --query-gpu=memory.used --format=csv,noheader,nounits) | Select-Object -First 1)
}

function Invoke-Json([string]$Url, $Body) {
  $json = $Body | ConvertTo-Json -Depth 5 -Compress
  Invoke-RestMethod -Method Post -Uri $Url -ContentType 'application/json; charset=utf-8' `
    -Body ([Text.Encoding]::UTF8.GetBytes($json)) -TimeoutSec 300
}

function Start-LlamaServer([string]$Name, [string[]]$ServerArgs, [int]$Port) {
  if (Get-NetTCPConnection -LocalPort $Port -State Listen -ErrorAction SilentlyContinue) {
    throw "端口 $Port 已被占用"
  }
  $out = Join-Path $logDir "$Name.out.log"
  $err = Join-Path $logDir "$Name.err.log"
  $proc = Start-Process -FilePath $server -ArgumentList $ServerArgs -NoNewWindow -PassThru `
    -RedirectStandardOutput $out -RedirectStandardError $err
  $sw = [Diagnostics.Stopwatch]::StartNew()
  while ($true) {
    if ($proc.HasExited) { throw "$Name 启动失败（退出码 $($proc.ExitCode)），日志：$err" }
    try {
      $h = Invoke-RestMethod -Uri "http://127.0.0.1:$Port/health" -TimeoutSec 2
      if ($h.status -eq 'ok') { break }
    } catch { }
    if ($sw.Elapsed.TotalSeconds -gt 120) {
      Stop-Process -Id $proc.Id -Force
      throw "$Name 在 120 秒内没有就绪，日志：$err"
    }
    Start-Sleep -Milliseconds 300
  }
  Write-Host ("{0} 就绪，用时 {1:N1} 秒" -f $Name, $sw.Elapsed.TotalSeconds)
  Select-String -Path $err -Pattern 'offloaded \d+/\d+ layers', 'model buffer size', 'compute buffer size' |
    ForEach-Object { Write-Host "    $($_.Line.Trim())" }
  return $proc
}

function Get-Norm($v) {
  $s = 0.0
  foreach ($x in $v) { $s += $x * $x }
  [Math]::Sqrt($s)
}

function Get-Cosine($a, $b) {
  $dot = 0.0
  for ($i = 0; $i -lt $a.Count; $i++) { $dot += $a[$i] * $b[$i] }
  $dot / ((Get-Norm $a) * (Get-Norm $b))
}

$procs = @()
try {
  $vram0 = Get-VramUsedMiB
  Write-Host "初始显存占用：$vram0 MiB"

  # ---------- 向量化模型 ----------
  $embedArgs = @('-m', "`"$embedModel`"", '--embedding', '--pooling', 'cls', '-ngl', '99',
    '--host', '127.0.0.1', '--port', "$EmbedPort", '-np', '4', '-c', '8192', '-b', '2048', '-ub', '2048')
  $procs += Start-LlamaServer 'bge-m3' $embedArgs $EmbedPort
  Start-Sleep -Seconds 2   # 等显存分配稳定后再测
  $vram1 = Get-VramUsedMiB
  Write-Host ("BGE-M3 加载后显存增加 {0} MiB" -f ($vram1 - $vram0))

  $sentences = @(
    '如何在 Go 中使用 context 取消一个 goroutine？',
    'Go 语言里怎样通过 context.Context 让协程停止运行？',
    'How do I cancel a goroutine with context in Go?',
    '今天晚饭想吃番茄炒蛋。'
  )
  $resp = Invoke-Json "http://127.0.0.1:$EmbedPort/v1/embeddings" @{ model = 'bge-m3'; input = $sentences }
  $emb = @($resp.data | Sort-Object index | ForEach-Object { , $_.embedding })
  $dim = $emb[0].Count
  $norm = Get-Norm $emb[0]
  $simZh = Get-Cosine $emb[0] $emb[1]
  $simEn = Get-Cosine $emb[0] $emb[2]
  $simNo = Get-Cosine $emb[0] $emb[3]
  Write-Host ("向量维度 {0}，向量长度 {1:N4}" -f $dim, $norm)
  Write-Host ("相似度：中文近义 {0:N3}，中英同义 {1:N3}，无关句子 {2:N3}" -f $simZh, $simEn, $simNo)
  if ($dim -ne 1024) { throw "向量维度不是 1024" }
  if ([Math]::Abs($norm - 1) -gt 0.01) { Write-Warning "向量没有归一化（长度 $norm），入库时需要自行归一化" }
  if (-not ($simZh -gt $simNo -and $simEn -gt $simNo)) { throw "语义相似度不符合预期" }

  # 批量向量化测速：32 段中文
  $base = 'Go 的 context 包用于在 API 边界和多个 goroutine 之间传递截止时间、取消信号以及请求范围内的数据。' +
    '调用 cancel 函数后，所有监听 ctx.Done() 的 goroutine 都会收到通知并尽快退出，从而避免资源泄漏。'
  $batch = @(1..32 | ForEach-Object { "第 $_ 段：" + ($base * 2) })
  $tok = (Invoke-Json "http://127.0.0.1:$EmbedPort/tokenize" @{ content = $batch[0] }).tokens.Count
  # 第一次处理这种规模的批次时，Vulkan 要编译计算管线，单独计时
  $sw = [Diagnostics.Stopwatch]::StartNew()
  $null = Invoke-Json "http://127.0.0.1:$EmbedPort/v1/embeddings" @{ model = 'bge-m3'; input = $batch }
  $sw.Stop()
  Write-Host ("批量向量化首次请求（含管线编译）：{0:N0} ms" -f $sw.Elapsed.TotalMilliseconds)
  $sw = [Diagnostics.Stopwatch]::StartNew()
  $null = Invoke-Json "http://127.0.0.1:$EmbedPort/v1/embeddings" @{ model = 'bge-m3'; input = $batch }
  $sw.Stop()
  Write-Host ("批量向量化稳定速度：32 段，每段约 {0} token，用时 {1:N0} ms，约 {2:N0} token/秒" -f `
    $tok, $sw.Elapsed.TotalMilliseconds, ($tok * $batch.Count / $sw.Elapsed.TotalSeconds))
  $vram2 = Get-VramUsedMiB
  Write-Host ("测速后显存占用 {0} MiB，比初始多 {1} MiB" -f $vram2, ($vram2 - $vram0))

  # ---------- 重排模型 ----------
  $rerankArgs = @('-m', "`"$rerankModel`"", '--reranking', '-ngl', '99',
    '--host', '127.0.0.1', '--port', "$RerankPort", '-np', '4', '-c', '8192', '-b', '2048', '-ub', '2048')
  $procs += Start-LlamaServer 'bge-reranker-v2-m3' $rerankArgs $RerankPort
  Start-Sleep -Seconds 2
  $vram3 = Get-VramUsedMiB
  Write-Host ("重排模型加载后显存增加 {0} MiB；两个模型合计比初始多 {1} MiB" -f ($vram3 - $vram2), ($vram3 - $vram0))

  $query = 'Go 中如何取消一个正在运行的 goroutine？'
  $docs = @(
    '番茄炒蛋要先把鸡蛋炒熟盛出，再炒番茄，最后混合翻炒。',
    '在 Go 中，可以把 context.Context 传给 goroutine，调用 cancel 函数后，goroutine 通过监听 ctx.Done() 退出。',
    'Go 的 channel 用于 goroutine 之间的通信。',
    'Python 的 asyncio 使用事件循环调度协程。'
  )
  $rr = Invoke-Json "http://127.0.0.1:$RerankPort/v1/rerank" @{ model = 'bge-reranker-v2-m3'; query = $query; documents = $docs }
  $ranked = @($rr.results | Sort-Object relevance_score -Descending)
  Write-Host '重排结果（得分从高到低）：'
  foreach ($r in $ranked) { Write-Host ("  {0,8:N3}  {1}" -f $r.relevance_score, $docs[$r.index]) }
  if ($ranked[0].index -ne 1) { throw "重排结果不符合预期：最相关的文档没有排在第一" }

  # 重排测速：30 个候选
  $cands = @(1..30 | ForEach-Object { "候选 $_：" + $base })
  $body = @{ model = 'bge-reranker-v2-m3'; query = $query; documents = $cands }
  $sw = [Diagnostics.Stopwatch]::StartNew()
  $null = Invoke-Json "http://127.0.0.1:$RerankPort/v1/rerank" $body
  $sw.Stop()
  Write-Host ("重排 30 个候选，首次请求（含管线编译）：{0:N0} ms" -f $sw.Elapsed.TotalMilliseconds)
  $sw = [Diagnostics.Stopwatch]::StartNew()
  $null = Invoke-Json "http://127.0.0.1:$RerankPort/v1/rerank" $body
  $sw.Stop()
  Write-Host ("重排 30 个候选，稳定耗时：{0:N0} ms" -f $sw.Elapsed.TotalMilliseconds)
  Write-Host '冒烟测试通过'
}
finally {
  foreach ($p in $procs) {
    if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force }
  }
}
