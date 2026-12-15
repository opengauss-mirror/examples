[CmdletBinding()]
param(
    [string]$DatabaseHost = '127.0.0.1',
    [int]$DatabasePort = 3308,
    [string]$DatabaseName = 'tomcat_jdbc_test',
    [string]$DatabaseUser = 'tomcat_jdbc_test',
    [switch]$RestartRecovery
)

$ErrorActionPreference = 'Stop'
$projectDirectory = $PSScriptRoot
$pomPath = Join-Path $projectDirectory 'pom.xml'
$wrapperDirectory = Join-Path (Split-Path $projectDirectory -Parent) 'JavaLogin'
$wrapperPath = Join-Path $wrapperDirectory 'mvnw.cmd'
$securePassword = Read-Host "Enter the ${DatabaseUser} MySQL native password" -AsSecureString
$passwordPointer = [IntPtr]::Zero
$plainPassword = $null
$savedEnvironment = @{}
foreach ($name in @('OPENGAUSS_MYSQL_URL', 'OPENGAUSS_MYSQL_USERNAME',
        'OPENGAUSS_MYSQL_PASSWORD', 'MAVEN_BASEDIR', 'JAVA_HOME')) {
    $savedEnvironment[$name] = [Environment]::GetEnvironmentVariable($name, 'Process')
}

function Invoke-MavenStep {
    param(
        [Parameter(Mandatory = $true)]
        [string]$Title,
        [Parameter(Mandatory = $true)]
        [string[]]$Arguments
    )

    Write-Host ""
    Write-Host "[RUN] $Title"
    & $script:MavenExecutable -f $pomPath @Arguments
    if ($LASTEXITCODE -ne 0) {
        throw "$Title failed with exit code $LASTEXITCODE."
    }
}

function Write-SurefireTestSummary {
    # 10 configuration + 6 assertion/concurrency regressions + 33 pool/entry regressions + 12 openGauss tests.
    $expectedTestCount = 61
    $totalTestCount = 0
    $failedTestCount = 0
    $skippedTestCount = 0
    $reportDirectory = Join-Path $projectDirectory 'target\surefire-reports'
    $reportFiles = Get-ChildItem -LiteralPath $reportDirectory -Filter 'TEST-*.xml' `
        -ErrorAction SilentlyContinue | Sort-Object Name
    if ($null -eq $reportFiles -or $reportFiles.Count -eq 0) {
        throw "No Surefire XML reports were found under $reportDirectory."
    }

    Write-Host ""
    Write-Host '[ASSERTION RESULTS]'
    foreach ($reportFile in $reportFiles) {
        [xml]$report = Get-Content -LiteralPath $reportFile.FullName -Encoding UTF8 -Raw
        foreach ($testCase in @($report.testsuite.testcase)) {
            $totalTestCount++
            $status = if ($null -ne $testCase.failure -or $null -ne $testCase.error) {
                $failedTestCount++
                'FAIL'
            } elseif ($null -ne $testCase.skipped) {
                $skippedTestCount++
                'SKIP'
            } else {
                'PASS'
            }
            Write-Host ("{0,-4} {1}" -f $status, $testCase.name)
        }
    }

    if ($totalTestCount -ne $expectedTestCount -or $failedTestCount -ne 0 -or $skippedTestCount -ne 0) {
        throw "Assertion summary rejected: expected=$expectedTestCount, actual=$totalTestCount, failed=$failedTestCount, skipped=$skippedTestCount."
    }
}

try {
    $passwordPointer = [Runtime.InteropServices.Marshal]::SecureStringToBSTR($securePassword)
    $plainPassword = [Runtime.InteropServices.Marshal]::PtrToStringBSTR($passwordPointer)
    if ([string]::IsNullOrEmpty($plainPassword)) {
        throw 'The database password must not be empty.'
    }

    $env:OPENGAUSS_MYSQL_URL = "jdbc:mysql://${DatabaseHost}:${DatabasePort}/${DatabaseName}?useSSL=false&allowPublicKeyRetrieval=true&serverTimezone=UTC&characterEncoding=UTF-8&useServerPrepStmts=true&cachePrepStmts=true&connectTimeout=3000&socketTimeout=5000"
    $env:OPENGAUSS_MYSQL_USERNAME = $DatabaseUser
    $env:OPENGAUSS_MYSQL_PASSWORD = $plainPassword

    $maven = Get-Command mvn -ErrorAction SilentlyContinue
    if ($null -ne $maven) {
        $script:MavenExecutable = $maven.Source
    } elseif (Test-Path -LiteralPath $wrapperPath) {
        if ([string]::IsNullOrWhiteSpace($env:JAVA_HOME)) {
            $javaExecutable = (Get-Command java -ErrorAction Stop).Source
            $env:JAVA_HOME = Split-Path (Split-Path $javaExecutable -Parent) -Parent
        }
        $env:MAVEN_BASEDIR = $wrapperDirectory
        $script:MavenExecutable = $wrapperPath
    } else {
        $cachedMaven = Get-ChildItem -Path (Join-Path $HOME '.m2\wrapper\dists') `
            -Filter 'mvn.cmd' -Recurse -ErrorAction SilentlyContinue |
            Select-Object -First 1 -ExpandProperty FullName
        if ([string]::IsNullOrWhiteSpace($cachedMaven)) {
            throw 'Maven was not found in PATH, examples/JavaLogin, or the local Maven Wrapper cache.'
        }
        $script:MavenExecutable = $cachedMaven
    }

    Write-Host '[RUNTIME]'
    & java -version
    & $script:MavenExecutable -version
    Write-Host "[INFO] Target: ${DatabaseHost}:${DatabasePort}/${DatabaseName}; user=${DatabaseUser}"
    if ($RestartRecovery) {
        Invoke-MavenStep -Title 'Human-operated database restart recovery' -Arguments @(
            'compile',
            'exec:java',
            '-Dexec.mainClass=org.opengauss.tomcatjdbc.TomcatJdbcRestartRecoveryExample'
        )
        Write-Host ""
        Write-Host '[PASS] Database restart recovery verification completed successfully.'
    } else {
        Invoke-MavenStep -Title 'Automated assertion tests' -Arguments @('clean', 'test')
        Write-SurefireTestSummary
        Invoke-MavenStep -Title 'Human-confirmed end-to-end example' -Arguments @('exec:java')
        Write-Host ""
        Write-Host '[PASS] Automated tests and the end-to-end example both completed successfully.'
    }
} finally {
    foreach ($name in $savedEnvironment.Keys) {
        [Environment]::SetEnvironmentVariable($name, $savedEnvironment[$name], 'Process')
    }
    Remove-Variable MavenExecutable -Scope Script -ErrorAction SilentlyContinue
    $plainPassword = $null
    if ($passwordPointer -ne [IntPtr]::Zero) {
        [Runtime.InteropServices.Marshal]::ZeroFreeBSTR($passwordPointer)
    }
    $securePassword.Dispose()
}
