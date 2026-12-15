# Local development launch. Docker Compose is the deployment path.
$ErrorActionPreference = 'Stop'
Set-Location -LiteralPath $PSScriptRoot
if (-not (Test-Path -LiteralPath 'dist/web/index.html')) {
    throw 'Build the web app first. For a clean checkout, see PERSONAL-MAIL.md.'
}
if (Get-NetTCPConnection -LocalPort 8772 -State Listen -ErrorAction SilentlyContinue) {
    throw 'Port 8772 is already in use. If Personal Mail is already running, visit http://127.0.0.1:8772/.'
}
New-Item -ItemType Directory -Force -Path target | Out-Null
Push-Location -LiteralPath relay
try {
    go build -trimpath -o ../target/personal-mail.exe .
    if ($LASTEXITCODE -ne 0) { throw 'Could not build the Go relay.' }
} finally { Pop-Location }
# Read only the named provider credentials after building. Never copy the shared file.
$priorJev = $env:TYPESAFE_API_KEY
$priorOpenAI = $env:OPENAI_API_KEY
try {
    $keyFile = Join-Path ([Environment]::GetFolderPath('Desktop')) 'shared\api keys.md'
    $needOpenAI = -not $priorOpenAI -and -not $env:LLM_ENDPOINT
    if ((-not $priorJev -or $needOpenAI) -and (Test-Path -LiteralPath $keyFile)) {
        foreach ($line in [IO.File]::ReadLines($keyFile)) {
            if (-not $env:TYPESAFE_API_KEY -and $line -cmatch '^\s*(?:DF_JEV_API_KEY|TYPESAFE_API_KEY)\s*=\s*(\S+)\s*$') {
                $env:TYPESAFE_API_KEY = $Matches[1].Trim('"',"'")
            }
            if ($needOpenAI -and $line -cmatch '^\s*OPENAI_API_KEY\s*=\s*(\S+)\s*$') {
                $env:OPENAI_API_KEY = $Matches[1].Trim('"',"'")
                $needOpenAI = $false
            }
            if ($env:TYPESAFE_API_KEY -and -not $needOpenAI) { break }
        }
        $line = $null
        $Matches = $null
    }
    & .\target\personal-mail.exe -root dist/web -db data/inbox.sqlite
} finally {
    $env:TYPESAFE_API_KEY = $priorJev
    $env:OPENAI_API_KEY = $priorOpenAI
}
