# Installs Gatehouse for you alone, in %LOCALAPPDATA%\Programs\gatehouse, and adds that folder to your own PATH.
# No administrator rights are needed. To undo: gatehouse uninstall
#
#   irm @URL@/latest/download/install.ps1 | iex
#
# Settings, all optional: $env:GATEHOUSE_VERSION, $env:GATEHOUSE_INSTALL_DIR, $env:GATEHOUSE_NO_PATH, $env:GATEHOUSE_DOWNLOAD_URL

function Install-Gatehouse {
    $ErrorActionPreference = 'Stop'
    $ProgressPreference = 'SilentlyContinue' # the progress bar makes downloads many times slower
    if ([Net.ServicePointManager]::SecurityProtocol -ne 0) {
        [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
    }

    $base = '@URL@'
    if ($env:GATEHOUSE_DOWNLOAD_URL) { $base = $env:GATEHOUSE_DOWNLOAD_URL }
    $base = $base.TrimEnd('/')

    # A 32-bit PowerShell on 64-bit Windows says x86 here and tells the truth in the second one.
    $cpu = $env:PROCESSOR_ARCHITECTURE
    if ($env:PROCESSOR_ARCHITEW6432) { $cpu = $env:PROCESSOR_ARCHITEW6432 }
    switch ($cpu) {
        'AMD64' { $arch = 'amd64' }
        'ARM64' { $arch = 'arm64' }
        default { throw "Gatehouse was not installed: there is no version for $cpu processors." }
    }

    $tmp = Join-Path ([IO.Path]::GetTempPath()) ('gatehouse-' + [Guid]::NewGuid())
    New-Item -ItemType Directory -Path $tmp | Out-Null
    try {
        $version = $env:GATEHOUSE_VERSION
        if (-not $version) {
            Invoke-WebRequest -UseBasicParsing "$base/latest/download/version.txt" -OutFile (Join-Path $tmp 'version')
            $version = (Get-Content -Raw (Join-Path $tmp 'version')).Trim()
        }
        $version = $version.TrimStart('v')
        if ($version -notmatch '^[0-9A-Za-z.-]+$') { throw 'Gatehouse was not installed: the download address did not give a version number.' }

        $file = "gatehouse_${version}_windows_$arch.zip"
        $zip = Join-Path $tmp $file
        Write-Host "Downloading Gatehouse $version for windows/$arch"
        Invoke-WebRequest -UseBasicParsing "$base/download/v$version/checksums.txt" -OutFile (Join-Path $tmp 'checksums.txt')
        Invoke-WebRequest -UseBasicParsing "$base/download/v$version/$file" -OutFile $zip
        $want = Get-Content (Join-Path $tmp 'checksums.txt') | ForEach-Object {
            $sum, $name = $_ -split '\s+', 2
            if ($name -and $name.TrimStart('*') -eq $file) { $sum }
        }
        if (-not $want) { throw "Gatehouse was not installed: $file is not in the list of checksums." }
        if ((Get-FileHash -Algorithm SHA256 $zip).Hash -ne $want) {
            throw 'Gatehouse was not installed: the download is damaged or was changed on the way (its checksum is wrong).'
        }
        Expand-Archive -Path $zip -DestinationPath (Join-Path $tmp 'new')
        $new = Join-Path (Join-Path $tmp 'new') 'gatehouse.exe'

        $dir = $env:GATEHOUSE_INSTALL_DIR
        if (-not $dir) { $dir = Join-Path (Join-Path $env:LOCALAPPDATA 'Programs') 'gatehouse' }
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        $exe = Join-Path $dir 'gatehouse.exe'
        if (Test-Path $exe) {
            # A running program cannot be overwritten, but it can be moved aside.
            Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
            Move-Item $exe "$exe.old" -Force
        }
        Copy-Item $new $exe
        Remove-Item "$exe.old" -Force -ErrorAction SilentlyContinue
        Write-Host "Installed $exe"

        if (-not $env:GATEHOUSE_NO_PATH) { Add-GatehousePath $dir }
    }
    finally {
        Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
    }

    Write-Host ''
    Write-Host "Next, go to your project's folder and start it:"
    Write-Host ''
    Write-Host '  cd your-project'
    Write-Host '  gatehouse'
}

function Add-GatehousePath($dir) {
    # Read and write the setting as it is stored, so parts such as %USERPROFILE% in it stay as they are.
    $key = [Microsoft.Win32.Registry]::CurrentUser.OpenSubKey('Environment', $true)
    $now = $key.GetValue('Path', '', [Microsoft.Win32.RegistryValueOptions]::DoNotExpandEnvironmentNames)
    if (($now -split ';' | ForEach-Object { $_.TrimEnd('\') }) -notcontains $dir) {
        $key.SetValue('Path', (($now.TrimEnd(';'), $dir | Where-Object { $_ }) -join ';'), [Microsoft.Win32.RegistryValueKind]::ExpandString)
        # Setting any variable this way tells open programs that the settings changed.
        [Environment]::SetEnvironmentVariable('GATEHOUSE_PATH_CHANGED', $null, 'User')
        Write-Host "Added $dir to your PATH"
    }
    $key.Close()
    if (($env:Path -split ';') -notcontains $dir) { $env:Path = "$env:Path;$dir" }
}

Install-Gatehouse
