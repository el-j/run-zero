package driver

import "github.com/el-j/run-zero/docker"

// ActionsCacheEnv carries the URL of the local actions/cache server to a runner.
// It is set only when ACTIONS_CACHE_ENABLED; docker/start.sh reads it in containers.
const ActionsCacheEnv = "RUNZERO_ACTIONS_CACHE_URL"

// ActionsCacheRunnerEnv is the RunnerSpec.Env that points a new runner at the cache
// server; nil when the cache is off.
func ActionsCacheRunnerEnv(enabled bool, serverURL string) map[string]string {
	if !enabled {
		return nil
	}
	return map[string]string{ActionsCacheEnv: serverURL}
}

// actionsCacheSetup returns the bash that points the runner in the current directory
// at the cache server, to be run before config.sh; empty when the cache is off.
func actionsCacheSetup(spec RunnerSpec) string {
	url := spec.Env[ActionsCacheEnv]
	if url == "" {
		return ""
	}
	return "export " + ActionsCacheEnv + "=" + shellQuote(url) + "\n" + docker.ActionsCacheScript + "runzero_use_actions_cache . || true\n"
}

// winActionsCacheSetup is the PowerShell counterpart of docker/actions-cache.sh. A
// Windows guest that cannot reach the server keeps the stock runner and GitHub's cache.
func winActionsCacheSetup(spec RunnerSpec) string {
	if spec.Env[ActionsCacheEnv] == "" {
		return ""
	}
	return `try { ` +
		`$rzUrl = $env:` + ActionsCacheEnv + ` + '/'; $rzHost = ([Uri]$rzUrl).Host; ` +
		`if (-not (Resolve-DnsName $rzHost -ErrorAction SilentlyContinue)) { ` +
		`$rzGw = (Get-NetRoute -DestinationPrefix '0.0.0.0/0' | Sort-Object RouteMetric | Select-Object -First 1).NextHop; ` +
		`Add-Content ($env:SystemRoot + '\System32\drivers\etc\hosts') ([Environment]::NewLine + $rzGw + ' ' + $rzHost) }; ` +
		`if ((Invoke-RestMethod -TimeoutSec 5 ($rzUrl + 'health')) -ne 'healthy') { throw 'server not healthy' }; ` +
		`$rzDll = Join-Path (Get-Location).Path 'bin\Runner.Worker.dll'; $rzRaw = [Text.Encoding]::GetEncoding(28591); ` +
		`$rzOld = $rzRaw.GetString([IO.File]::ReadAllBytes($rzDll)); ` +
		`$rzFrom = [char]39 + $rzRaw.GetString([Text.Encoding]::Unicode.GetBytes('ACTIONS_RESULTS_URL')) + [char]0; ` +
		`$rzTo = [char]39 + $rzRaw.GetString([Text.Encoding]::Unicode.GetBytes('ACTIONS_RESULTS_ORL')) + [char]0; ` +
		`if ([regex]::Matches($rzOld, [regex]::Escape($rzFrom)).Count -ne 1) { throw 'runner version not supported' }; ` +
		`[IO.File]::WriteAllBytes($rzDll + '.runzero', $rzRaw.GetBytes($rzOld.Replace($rzFrom, $rzTo))); ` +
		`Move-Item -Force -ErrorAction Stop ($rzDll + '.runzero') $rzDll; $env:ACTIONS_RESULTS_URL = $rzUrl ` +
		`} catch { Write-Host ('Actions cache server not used: ' + $_) }; `
}
