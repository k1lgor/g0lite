# Install g0lite and g0 on Windows from GitHub releases.
$ErrorActionPreference = 'Stop'
[Net.ServicePointManager]::SecurityProtocol = [Net.SecurityProtocolType]::Tls12

& {
  $repo = if ($env:G0LITE_REPO) { $env:G0LITE_REPO } else { 'k1lgor/g0lite' }
  $version = $env:G0LITE_VERSION
  $downloadBase = $env:G0LITE_DOWNLOAD_BASE
  if (-not $downloadBase) {
    if ($version) {
      $downloadBase = "https://github.com/$repo/releases/download/$version"
    } else {
      $downloadBase = "https://github.com/$repo/releases/latest/download"
    }
  }

  $archRaw = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
  switch ($archRaw.ToUpperInvariant()) {
    'AMD64' { $arch = 'amd64' }
    'ARM64' { $arch = 'arm64' }
    default { throw "Unsupported CPU architecture: $archRaw" }
  }

  $asset = "g0lite-windows-$arch.exe"
  $installDir = if ($env:G0LITE_INSTALL_DIR) { $env:G0LITE_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'Programs\g0lite' }
  $tmp = Join-Path ([IO.Path]::GetTempPath()) ("g0lite-install-" + [guid]::NewGuid().ToString('N'))
  New-Item -ItemType Directory -Force -Path $tmp | Out-Null
  try {
    $bin = Join-Path $tmp $asset
    $sums = Join-Path $tmp 'SHA256SUMS'
    Write-Host "Downloading $asset..."
    Invoke-WebRequest -Uri "$downloadBase/$asset" -OutFile $bin -UseBasicParsing
    Invoke-WebRequest -Uri "$downloadBase/SHA256SUMS" -OutFile $sums -UseBasicParsing

    $expected = $null
    foreach ($line in Get-Content -LiteralPath $sums) {
      if ($line -match '^([0-9a-fA-F]{64})\s+\*?(.+?)\s*$' -and $Matches[2] -eq $asset) {
        $expected = $Matches[1].ToLowerInvariant()
        break
      }
    }
    if (-not $expected) { throw "No checksum for $asset in SHA256SUMS" }
    $sha = [System.Security.Cryptography.SHA256]::Create()
    try {
      $stream = [System.IO.File]::OpenRead($bin)
      try {
        $actual = ([BitConverter]::ToString($sha.ComputeHash($stream))).Replace('-', '').ToLowerInvariant()
      } finally {
        $stream.Dispose()
      }
    } finally {
      $sha.Dispose()
    }
    if ($actual -ne $expected) {
      throw "Checksum mismatch for $asset (expected $expected, got $actual)"
    }

    New-Item -ItemType Directory -Force -Path $installDir | Out-Null
    Copy-Item -LiteralPath $bin -Destination (Join-Path $installDir 'g0lite.exe') -Force
    Copy-Item -LiteralPath $bin -Destination (Join-Path $installDir 'g0.exe') -Force
    Write-Host "Installed g0lite and g0 to $installDir"

    if (-not $env:G0LITE_NO_PATH) {
      $norm = $installDir.TrimEnd('\')
      $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
      $parts = @()
      if ($userPath) { $parts = @($userPath.Split(';') | Where-Object { $_ }) }
      $has = $false
      foreach ($p in $parts) {
        if ($p.TrimEnd('\') -ieq $norm) { $has = $true; break }
      }
      if (-not $has) {
        $newPath = if ($parts.Count -gt 0) { ($parts -join ';') + ';' + $installDir } else { $installDir }
        [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
        Write-Host "Added $installDir to your user PATH (new terminals will pick it up)."
      }
      $procHas = $false
      foreach ($p in ($env:Path -split ';')) {
        if ($p.TrimEnd('\') -ieq $norm) { $procHas = $true; break }
      }
      if (-not $procHas) { $env:Path = "$installDir;$env:Path" }
    }
    Write-Host 'Run: g0lite'
  } finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
  }
}
