import type { AgentSpawnInput, EngineInterface, ProcessRunResult, Register, TurnUsage } from 'claude-code'

import type { AgentRow, CacheState, Filter, Report, Spend, Tab, Ttl } from '../types'
import {
  candidateJobs,
  connectError,
  LIST_ACTIVITY,
  LIST_INVOCATIONS,
  LIST_JOBS,
  parseActivity,
  parseJobs,
  parseRuns,
  roleOf,
  socketFromStatus,
} from './api'
import { magusBin } from './bin'
import { copyFix } from './ui'
import { capacityText, holderText, parseBudget, refusalText, runsMagus, waiterText } from './budget'
import {
  budgetNotice,
  cacheNotice,
  costDelta,
  costStatus,
  dayKey,
  formatTokens,
  formatUsd,
  frontmatterModel,
  inferTtl,
  overSpawnCap,
  MODELS_FILE,
  parseModelRows,
  priceStepNotice,
  pricedModel,
  requestUsd,
  sessionUsd,
  spawnRefusal,
  spawnWarning,
  spendBreakdown,
  spendStatus,
  totalTokens,
} from './cost'
import type { RateTable, Usage } from './cost'
import { assess, inBand, statusText } from './health'
import type { BinaryInfo, Probe, ServerInfo } from './health'
import { registerJsonExplorer } from './json-view'
import { registerJsonlTables } from './jsonl-view'
import { registerRefLinks } from './refs-view'
import { MagusError, fail, fromPromise, ok, type Result } from './result'
import { readSettings } from './settings'
import type { Gate, Settings } from './settings'
import { age, COLOR, GLYPH, leaf, shadeOf, tintFor, treeLines } from './tree'

const PANE = 'magus'
const JOBS_POLL_MS = 15_000
const RUNS_POLL_MS = 5_000
const WATCH_POLL_MS = 3_000
// How long a read waits for `server status`, and how long the command itself may take:
// ten minutes is the most the engine allows.
const BUDGET_AFTER_START_MS = 3_000
const STATUS_WAIT_MS = 10_000
const STATUS_TIMEOUT_MS = 600_000
// A turn that ends this long after the last health check runs another, for what a shell or
// another session changed.
const HEALTH_MAX_AGE_MS = 120_000
// Reads this close together share one answer.
const STATUS_FRESH_MS = 10_000
// The pause after a command that timed out, doubled each time up to an hour.
const STATUS_RETRY_MS = 60_000
const STATUS_RETRY_MAX_MS = 3_600_000
const MAX_LINES = 300

const REPORT = { plugin: 'magus', key: 'report' } as const
const TAB = { plugin: 'magus', key: 'tab' } as const
const LISTING = { plugin: 'magus', key: 'listing' } as const
const RUNS = { plugin: 'magus', key: 'runs' } as const
const ERROR = { plugin: 'magus', key: 'error' } as const
const FILTER = { plugin: 'magus', key: 'filter' } as const
const SELECTED = { plugin: 'magus', key: 'selected' } as const
const WATCHING = { plugin: 'magus', key: 'watching' } as const
const WATCH_LINES = { plugin: 'magus', key: 'watchLines' } as const
const AGENTS = { plugin: 'magus', key: 'agents' } as const
const CACHE = { plugin: 'magus', key: 'cache' } as const
const HELD_FOR = { plugin: 'magus', key: 'heldFor' } as const
const SPEND = { plugin: 'magus', key: 'spend' } as const
const RATES_ERROR = { plugin: 'magus', key: 'ratesError' } as const
const BUDGET = { plugin: 'magus', key: 'budget' } as const
const BUDGET_ERROR = { plugin: 'magus', key: 'budgetError' } as const
const THEME = { plugin: 'magus', key: 'theme' } as const

// Module state, rebuilt by register on every load.
let settings: Settings = readSettings({})
const NO_RATES: RateTable = {
  checked: '',
  source: '',
  cacheWriteMultiplier: { '5m': 1.25, '1h': 2 },
  defaultCacheReadMultiplier: 0.1,
  models: [],
}
let rates: RateTable = NO_RATES
// The TTL Claude Code last reported (on a model switch), which outranks an observation.
let engineTtl: Ttl | null = null
let healthInFlight: Promise<void> | null = null
// A magus command ran since the last health check, so the server may have changed.
let isHealthStale = false
let healthAt = 0
let budgetInFlight: Promise<void> | null = null
type StatusRead = { result: ProcessRunResult; at: number }
let statusInFlight: Promise<StatusRead | null> | null = null
let lastStatus: StatusRead | null = null
// Counts forgetServer calls: an answer asked for before the latest one is out of date.
let serverEpoch = 0
let statusTimeouts = 0
let statusRetryAt = 0
// The server's socket: undefined until magus was asked, null when it said no server runs.
let socket: string | null | undefined

const NO_SPEND: Spend = { mainUsd: 0, agentUsd: 0, isPartial: false }

const usageOf = (u: TurnUsage): Usage => ({
  input: u.input_tokens,
  output: u.output_tokens,
  cacheRead: u.cache_read_input_tokens,
  cacheCreation: u.cache_creation_input_tokens,
})

// ---------- health ----------

async function run(
  $: EngineInterface,
  argv: string[],
  cwd: string,
  timeoutMs = 10_000,
): Promise<ProcessRunResult | null> {
  try {
    return await $.process.run(argv, { cwd, timeoutMs })
  } catch {
    return null
  }
}

// One `server status` runs at a time. The engine settles a timed-out run only once the
// child is dead: SIGTERM, then SIGKILL two seconds later.
async function runServerStatus($: EngineInterface, bin: string, root: string): Promise<StatusRead | null> {
  const epoch = serverEpoch
  const startedAt = await $.clock.now()
  const result = await run($, [bin, '-s', 'server', 'status', '-o', 'json'], root, STATUS_TIMEOUT_MS)
  const at = await $.clock.now()
  if (result === null) {
    if (at - startedAt >= STATUS_TIMEOUT_MS) {
      statusRetryAt = at + Math.min(STATUS_RETRY_MS * 2 ** statusTimeouts, STATUS_RETRY_MAX_MS)
      statusTimeouts++
    }
    return null
  }
  statusTimeouts = 0
  if (epoch !== serverEpoch) return runServerStatus($, bin, root)
  lastStatus = { result, at }
  socket = socketFromStatus(result.stdout)
  return lastStatus
}

// null is no answer yet, and the command runs on. No repeating timer may call this: it
// starts a program, and every open session would.
async function serverStatus($: EngineInterface, bin: string, root: string): Promise<StatusRead | null> {
  const now = await $.clock.now()
  if (statusInFlight === null) {
    if (lastStatus !== null && now - lastStatus.at < STATUS_FRESH_MS) return lastStatus
    if (now < statusRetryAt) return null
    statusInFlight = runServerStatus($, bin, root).finally(() => {
      statusInFlight = null
    })
  }
  let giveUp: () => void = () => {}
  const waited = new Promise<null>(resolve => {
    giveUp = () => resolve(null)
  })
  // A sleep would reject when the mod is unloaded.
  const timer = $.clock.after(STATUS_WAIT_MS, () => giveUp())
  try {
    return await Promise.race([statusInFlight, waited])
  } finally {
    timer.cancel()
  }
}

async function binaryInfo($: EngineInterface, path: string, root: string): Promise<BinaryInfo | null> {
  const r = await run($, [path, 'version', '-o', 'json'], root, 5_000)
  if (r?.exitCode !== 0) return null
  try {
    const v = JSON.parse(r.stdout) as { version?: string; commit?: string }
    return { path, version: v.version ?? '', commit: v.commit ?? '' }
  } catch {
    return null
  }
}

async function serverInfo($: EngineInterface, bin: string, root: string): Promise<ServerInfo | null> {
  // Prints the report, with server null, when no server is running.
  const read = await serverStatus($, bin, root)
  if (read === null) return null
  try {
    const s = JSON.parse(read.result.stdout) as {
      server?: unknown
      pool?: { version?: string }
      mcp_endpoint?: { state?: string; note?: string }
    }
    return {
      isRunning: s.server != null,
      version: s.pool?.version ?? '',
      mcpState: s.mcp_endpoint?.state ?? '',
      mcpNote: s.mcp_endpoint?.note ?? '',
    }
  } catch {
    return null
  }
}

export async function probe($: EngineInterface, root: string): Promise<Result<Probe | null>> {
  const hasMagusfile = await fromPromise($.fs.exists(`${root}/magusfile.buzz`))
  if (hasMagusfile.error) return hasMagusfile
  if (!hasMagusfile.value) return ok(null)
  let goMod = ''
  try {
    goMod = await $.fs.read(`${root}/go.mod`)
  } catch {
    // No go.mod, or one that will not read: either way not the magus source tree.
  }
  const isMagusSource = /^module github\.com\/egladman\/magus\s*$/m.test(goMod)
  const local = await fromPromise($.fs.exists(`${root}/magus`))
  if (local.error) return local
  const hasLocalBinary = local.value

  const which = hasLocalBinary ? null : await run($, ['/bin/sh', '-c', 'command -v magus'], root, 5_000)
  const pathBinary = which?.exitCode === 0 && which.stdout.trim() !== '' ? which.stdout.trim() : null

  const bin = hasLocalBinary ? `${root}/magus` : pathBinary
  const server = bin === null ? null : await serverInfo($, bin, root)
  // The version is only compared with a running server's.
  const binary = bin !== null && server?.isRunning ? await binaryInfo($, bin, root) : null
  return ok({ isMagusSource, hasLocalBinary, pathBinary, binary, server })
}

// Runs from a timer so the probes (a few seconds of subprocesses) outlive the dispatch.
function scheduleHealth($: EngineInterface): void {
  $.clock.after(0, () => void checkHealth($))
}

async function checkHealth($: EngineInterface): Promise<void> {
  healthInFlight ??= checkHealthOnce($).finally(() => {
    healthInFlight = null
  })
  return healthInFlight
}

async function checkHealthOnce($: EngineInterface): Promise<void> {
  isHealthStale = false
  healthAt = await $.clock.now()
  const p = await probe($, await $.session.root())
  if (p.error) $.ui.toast(`magus health probe failed: ${p.error.message}`)
  const next: Report | null =
    p.error || p.value === null ? null : { issues: assess(p.value), checkedAt: await $.clock.now() }
  await $.state.set(REPORT, next)
  await refreshStatus($)
}

// ---------- build budget ----------

// Only the pane's Budget tab draws it, so nothing is read while that is closed.
async function refreshShownBudget($: EngineInterface): Promise<void> {
  const { value: tab = 'jobs' } = await $.state.get(TAB)
  if (tab === 'budget' && (await isPaneOpen($))) await readBudget($)
}

async function readBudget($: EngineInterface): Promise<void> {
  budgetInFlight ??= readBudgetOnce($).finally(() => {
    budgetInFlight = null
  })
  return budgetInFlight
}

async function readBudgetOnce($: EngineInterface): Promise<void> {
  const root = await $.session.root()
  if (!(await $.fs.exists(`${root}/magusfile.buzz`))) return
  const bin = await magusBin($, root)
  const read = bin.error ? null : await serverStatus($, bin.value.path, root)
  if (read === null) {
    await $.state.set(BUDGET_ERROR, 'magus server status -o json has not answered')
    await refreshStatus($)
    return
  }
  const { result: r, at: readAt } = read
  const parsed = parseBudget(r.stdout)
  if (parsed.error) {
    await $.state.set(
      BUDGET_ERROR,
      r.exitCode !== 0 ? `${parsed.error.message} (exit ${r.exitCode})` : parsed.error.message,
    )
  } else {
    await $.state.set(BUDGET, { budget: parsed.value, readAt })
    await $.state.set(BUDGET_ERROR, null)
  }
  await refreshStatus($)
}

// ---------- status line ----------

// One entry, labeled with the mod's name: the health issues, then what the
// session and the day have cost.
async function refreshStatus($: EngineInterface): Promise<void> {
  const { value: report = null } = await $.state.get(REPORT)
  const { value: spend = NO_SPEND } = await $.state.get(SPEND)
  const health = report ? statusText(report.issues) : ''
  const cost = costStatus(spend, settings.sessionBudgetUsd) ?? ''
  $.ui.status([health, cost].filter(p => p !== '').join(' · ') || undefined)
}

// ---------- cost ----------

// The prices come from magus's models file, the one table the guard prices
// with too. Without it nothing is priced, and the band says so.
async function loadRates($: EngineInterface): Promise<void> {
  rates = NO_RATES
  const root = await fromPromise($.session.root())
  if (root.error) return void (await $.state.set(RATES_ERROR, `no model prices: ${root.error.message}`))
  const path = `${root.value}/${MODELS_FILE}`
  const exists = await fromPromise($.fs.exists(path))
  if (!exists.error && !exists.value) {
    const fix = 'run `./magus agent harness install` to write it'
    return void (await $.state.set(RATES_ERROR, `no model prices: ${MODELS_FILE} is missing; ${fix}`))
  }
  const read = await fromPromise($.fs.read(path))
  const parsed = read.error ? read : parseModelRows(read.value)
  if (parsed.error) return void (await $.state.set(RATES_ERROR, `no model prices: ${parsed.error.message}`))
  rates = parsed.value
  await $.state.set(RATES_ERROR, null)
}

function resolveTtl(observed: Ttl | null, previous: CacheState | null): Pick<CacheState, 'ttl' | 'ttlSource'> {
  if (settings.cacheTtl !== 'auto') return { ttl: settings.cacheTtl, ttlSource: 'setting' }
  if (engineTtl !== null) return { ttl: engineTtl, ttlSource: 'engine' }
  if (observed !== null) return { ttl: observed, ttlSource: 'observed' }
  if (previous && previous.ttlSource === 'observed') return { ttl: previous.ttl, ttlSource: 'observed' }
  return { ttl: '5m', ttlSource: 'assumed' }
}

// Records the main conversation's response: when it arrived, what it re-sends next, and
// what its cache hit or miss says about the TTL.
async function recordMainResponse($: EngineInterface, usage: TurnUsage | undefined): Promise<void> {
  const now = await $.clock.now()
  const { value: prev = null } = await $.state.get(CACHE)
  const u = usage ? usageOf(usage) : null
  const observed = u && prev && prev.lastResponseAt > 0 ? inferTtl(now - prev.lastResponseAt, u) : null
  const context = (await $.session.usage()).context.tokens ?? (u ? totalTokens(u) : 0)
  const next: CacheState = {
    lastResponseAt: now,
    contextTokens: context,
    model: usage?.model ?? (await $.session.model()),
    ...resolveTtl(observed, prev),
  }
  await $.state.set(CACHE, next)
  if (usage && u) await addSpend($, 'mainUsd', requestUsd(rates, usage.model, u, next.ttl))
  await refreshStatus($)
}

// Adds one response's cost to the session's total; a null cost is a model the rates do not
// price, which marks the total as a floor.
async function addSpend($: EngineInterface, who: 'mainUsd' | 'agentUsd', usd: number | null): Promise<void> {
  const { value: spend = NO_SPEND } = await $.state.get(SPEND)
  await $.state.set(SPEND, usd === null ? { ...spend, isPartial: true } : { ...spend, [who]: spend[who] + usd })
  await recordClaudeCost($)
}

// Reads Claude Code's own session total and adds what it grew by to today's
// total in the store, so a session past midnight splits across both days.
// Two sessions writing one day at once can lose one delta; the next adds on.
async function recordClaudeCost($: EngineInterface): Promise<void> {
  const usage = await fromPromise($.session.usage())
  const usd = usage.error ? undefined : usage.value.cost?.usd
  const { value: spend = NO_SPEND } = await $.state.get(SPEND)
  if (usd === undefined) {
    if ((spend.claudeUsd ?? null) !== null) await $.state.set(SPEND, { ...spend, claudeUsd: null })
    return
  }
  const delta = costDelta(spend.claudeUsd ?? null, usd)
  const key = dayKey(await $.clock.now())
  const stored = await fromPromise($.store.get(key))
  const before = typeof stored.value === 'number' ? stored.value : 0
  const day = before + delta
  if (delta > 0) {
    const written = await fromPromise($.store.set(key, day))
    if (written.error) $.ui.toast(`Today's spend was not saved: ${written.error.message}`)
  }
  await $.state.set(SPEND, { ...spend, claudeUsd: usd, dayUsd: day })
}

async function recordAgentUsage($: EngineInterface, agentId: string, usage: TurnUsage): Promise<void> {
  const { value: rows = [] } = await $.state.get(AGENTS)
  const { value: cache = null } = await $.state.get(CACHE)
  const u = usageOf(usage)
  const usd = requestUsd(rates, usage.model, u, cache?.ttl ?? '5m')
  // Counted before the row lookup: the list keeps 50 agents, the session's spend keeps all.
  await addSpend($, 'agentUsd', usd)
  await refreshStatus($)
  const row = rows.find(r => r.agentId === agentId)
  if (!row) return
  const tokens = row.tokens + totalTokens(u)
  await $.state.set(
    AGENTS,
    rows.map(r =>
      r.agentId === agentId ? { ...r, tokens, usd: usd === null || r.usd === null ? null : r.usd + usd } : r,
    ),
  )
}

// The model a spawn will run on, as the table prices it, read before the engine resolves
// one. The engine's order is the Agent call's model, the agent definition's, then
// CLAUDE_CODE_SUBAGENT_MODEL, then the parent's. null when it cannot be known here: the
// definition is a built-in or a plugin's, which no API exposes.
async function spawnModel($: EngineInterface, e: AgentSpawnInput): Promise<string | null> {
  if (e.fork) return pricedModel(rates, e.parentModel, e.parentModel)
  let model = e.model
  if (!model) {
    const def = await definitionModel($, e.subagentType)
    if (def === null) return null
    model = def || (await $.env.get('CLAUDE_CODE_SUBAGENT_MODEL')) || e.parentModel
  }
  return pricedModel(rates, model, e.parentModel)
}

// The model line of the agent's markdown definition: '' when it sets none, null when no
// file by that name exists. `general-purpose` has no file and sets none. The file name
// stands for the agent's name, which is how agent files are written.
async function definitionModel($: EngineInterface, type: string): Promise<string | null> {
  if (type === 'general-purpose') return ''
  if (!/^[\w.-]+$/.test(type)) return null
  const home = await $.env.get('HOME')
  for (const dir of [`${await $.session.root()}/.claude/agents`, home ? `${home}/.claude/agents` : '']) {
    if (dir === '') continue
    try {
      return frontmatterModel(await $.fs.read(`${dir}/${type}.md`)) ?? ''
    } catch {
      // No definition by that name here; the next directory may have it.
    }
  }
  return null
}

// ---------- jobs pane ----------

// Asks magus where its server listens: no client should resolve server.address on its
// own. The answer stands until a magus command ends or the pane is opened again.
async function discover($: EngineInterface): Promise<void> {
  if (socket !== undefined) return
  const root = await $.session.root()
  const bin = await magusBin($, root)
  if (!bin.error) await serverStatus($, bin.value.path, root)
}

// A magus command may start, stop or move the server, or change what it reports.
function forgetServer(): void {
  serverEpoch++
  socket = undefined
  lastStatus = null
}

// One unary Connect call over the server's socket. It starts no program, so a timer may
// call it. A failure keeps the socket: a server started again there writes a new token.
async function rpc($: EngineInterface, procedure: string, body: unknown): Promise<Result<string>> {
  if (socket === undefined) {
    return fail(new MagusError({ code: '', message: 'magus server status has not said where the server is.' }))
  }
  if (socket === null) {
    return fail(
      new MagusError({
        code: '',
        message: 'No magus server is running. Start one with `magus server start`, then run /magus again.',
      }),
    )
  }
  // The server writes a fresh token beside its socket each start.
  const token = await fromPromise($.fs.read(`${socket}.token`))
  if (token.error) {
    return fail(
      new MagusError({
        code: '',
        message: `Cannot read the server's token at ${socket}.token: ${token.error.message}`,
      }),
    )
  }
  const answered = await fromPromise(
    $.http.fetch(`http://magus${procedure}`, {
      method: 'POST',
      socketPath: socket,
      headers: {
        'Content-Type': 'application/json',
        'Connect-Protocol-Version': '1',
        'Magus-Proc-Token': token.value.trim(),
      },
      body: JSON.stringify(body),
    }),
  )
  if (answered.error) return answered
  const r = answered.value
  if (!r.ok) {
    return fail(new MagusError({ code: '', message: connectError(r.status, r.text) }))
  }
  return ok(r.text)
}

async function isPaneOpen($: EngineInterface): Promise<boolean> {
  return (await $.ui.panes()).some(p => p.id === PANE)
}

async function loadJobs($: EngineInterface): Promise<void> {
  const text = await rpc($, LIST_JOBS, {})
  const listing = text.error ? text : parseJobs(text.value, await $.clock.now())
  if (listing.error) {
    await $.state.set(ERROR, listing.error.message)
    return
  }
  await $.state.set(LISTING, listing.value)
  await $.state.set(ERROR, null)
}

async function loadRuns($: EngineInterface): Promise<void> {
  const text = await rpc($, LIST_INVOCATIONS, { pageSize: 25 })
  const runs = text.error ? text : parseRuns(text.value)
  if (runs.error) {
    await $.state.set(ERROR, runs.error.message)
    return
  }
  await $.state.set(RUNS, runs.value)
  await $.state.set(ERROR, null)
}

async function loadWatch($: EngineInterface): Promise<void> {
  const { value: id = null } = await $.state.get(WATCHING)
  if (id === null) return
  const text = await rpc($, LIST_ACTIVITY, { pageSize: 40, filter: { units: [id] } })
  const lines = text.error ? text : parseActivity(text.value)
  if (lines.error) {
    await $.state.set(ERROR, lines.error.message)
    return
  }
  await $.state.set(WATCH_LINES, lines.value)
}

async function pollJobs($: EngineInterface): Promise<void> {
  const { value: tab = 'jobs' } = await $.state.get(TAB)
  if (tab === 'jobs' && (await isPaneOpen($))) await loadJobs($)
}

async function pollRuns($: EngineInterface): Promise<void> {
  const { value: tab = 'jobs' } = await $.state.get(TAB)
  if (tab === 'runs' && (await isPaneOpen($))) await loadRuns($)
}

async function pollWatch($: EngineInterface): Promise<void> {
  if (await isPaneOpen($)) await loadWatch($)
}

async function showTab($: EngineInterface, tab: Tab): Promise<void> {
  await $.state.set(TAB, tab)
  if (tab === 'jobs' || tab === 'runs') await discover($)
  if (tab === 'jobs') await loadJobs($)
  if (tab === 'runs') await loadRuns($)
  if (tab === 'budget') await readBudget($)
}

async function readTheme($: EngineInterface): Promise<void> {
  const rows = await fromPromise($.config.list())
  const row = rows.value?.find(r => r.key === 'theme')
  await $.state.set(THEME, typeof row?.value === 'string' ? row.value : null)
}

async function recordSpawn($: EngineInterface, row: AgentRow): Promise<void> {
  const { value: rows = [] } = await $.state.get(AGENTS)
  await $.state.set(AGENTS, [row, ...rows].slice(0, 50))
}

async function recordFinish($: EngineInterface, agentId: string, outcome: string): Promise<void> {
  const { value: rows = [] } = await $.state.get(AGENTS)
  if (!rows.some(r => r.agentId === agentId && r.finishedAt === 0)) return
  const at = await $.clock.now()
  await $.state.set(
    AGENTS,
    rows.map(r => (r.agentId === agentId && r.finishedAt === 0 ? { ...r, finishedAt: at, outcome } : r)),
  )
}

// Opens the first of candidates the job store holds, after a fresh read so a job forked
// since the last poll is found.
async function openJob($: EngineInterface, candidates: string[]): Promise<void> {
  await showTab($, 'jobs')
  const { value: listing = null } = await $.state.get(LISTING)
  const id = candidates.find(c => listing?.rows.some(r => r.id === c)) ?? candidates[0] ?? null
  await $.state.set(SELECTED, id)
  await $.state.set(FILTER, 'all')
}

export const register: Register = (on, options) => {
  settings = readSettings(options)
  registerJsonExplorer(on)
  registerJsonlTables(on)
  registerRefLinks(on)

  on('session.start', async ($, e, next) => {
    await $.command.register({
      name: 'magus',
      description: "Show magus's jobs, runs, this session's agents and the build budget",
    })
    await loadRates($)
    scheduleHealth($)
    // These read the server's socket and start no program, however long a session idles.
    $.clock.every(JOBS_POLL_MS, () => void pollJobs($))
    $.clock.every(RUNS_POLL_MS, () => void pollRuns($))
    $.clock.every(WATCH_POLL_MS, () => void pollWatch($))
    await readTheme($)
    return next(e)
  })

  on('config.set', { key: 'theme' }, async ($, e, next) => {
    const result = await next(e)
    await readTheme($)
    return result
  })

  on('tool.call', { tool: 'Bash' }, async ($, e, next) => {
    if (!runsMagus(e.command)) return next(e)
    // One read while the run holds its budget; the read after it ends finds that released.
    $.clock.after(BUDGET_AFTER_START_MS, () => void refreshShownBudget($))
    const ran = await next(e)
    forgetServer()
    isHealthStale = true
    $.clock.after(0, () => void refreshShownBudget($))
    return ran
  })

  on('command.run', { command: 'magus' }, async $ => {
    await $.ui.open({ id: PANE, title: 'magus', focus: true })
    forgetServer()
    scheduleHealth($)
    const { value: tab = 'jobs' } = await $.state.get(TAB)
    $.clock.after(0, () => void showTab($, tab))
    return { text: 'magus pane opened.' }
  })

  on('turn.complete', async ($, e, next) => {
    if (e.agentId) {
      await recordFinish($, e.agentId, e.isAborted ? 'aborted' : e.reason)
      if (e.usage) await recordAgentUsage($, e.agentId, e.usage)
    } else {
      await recordMainResponse($, e.usage)
      // Catches the server a turn just started, stopped or replaced.
      if (isHealthStale || (await $.clock.now()) - healthAt >= HEALTH_MAX_AGE_MS) scheduleHealth($)
    }
    return next(e)
  })

  on('classic.PostModelSwitch', async ($, e, next) => {
    engineTtl = e.cache_ttl
    const { value: cache = null } = await $.state.get(CACHE)
    if (cache !== null && settings.cacheTtl === 'auto') {
      await $.state.set(CACHE, { ...cache, ttl: e.cache_ttl, ttlSource: 'engine', model: e.to_model })
    }
    return next(e)
  })

  on('classic.SessionStart', async ($, e, next) => {
    if (e.prompt_cache_likely_expired && e.context_tokens) {
      const usd = e.estimated_cache_write_usd
      $.ui.toast(
        `Resumed with an expired prompt cache: the first prompt re-caches ${formatTokens(e.context_tokens)} tokens${
          usd === undefined ? '.' : ` (≈${formatUsd(usd)}, Claude Code's estimate).`
        }`,
      )
    }
    return next(e)
  })

  on('prompt.submit', async ($, e, next) => {
    if (e.origin && e.origin.kind !== 'composer') return next(e)
    const { value: cache = null } = await $.state.get(CACHE)
    if (cache === null) return next(e)
    const { value: spend = NO_SPEND } = await $.state.get(SPEND)

    const found: { mode: Gate; text: string }[] = []
    if (settings.cacheGate !== 'off') {
      const n = cacheNotice(cache, await $.clock.now(), 0, settings.gateMinTokens, rates)
      if (n?.isExpired) found.push({ mode: settings.cacheGate, text: n.text })
    }
    if (settings.priceStepGate !== 'off') {
      const n = priceStepNotice(rates, cache.model, cache.contextTokens, settings.priceStepMarginTokens)
      if (n) found.push({ mode: settings.priceStepGate, text: n.text })
    }
    if (settings.budgetGate !== 'off') {
      const text = budgetNotice(spend, settings.sessionBudgetUsd)
      if (text) found.push({ mode: settings.budgetGate, text })
    }
    if (found.length === 0) return next(e)
    // The gates speak once per response: each reads what that response left, and a
    // second submit before the next response, queued mid-turn or sent after a hold,
    // re-caches nothing more.
    const { value: heldFor = 0 } = await $.state.get(HELD_FOR)
    if (heldFor === cache.lastResponseAt) return next(e)
    await $.state.set(HELD_FOR, cache.lastResponseAt)
    for (const g of found) if (g.mode === 'warn') $.ui.toast(g.text)

    const holds = found.filter(g => g.mode === 'confirm')
    if (holds.length === 0) return next(e)
    const text = e.text
    $.clock.after(0, () => void $.prompt.fill({ text }))
    return { drop: `Held: ${holds.map(g => g.text).join(' ')} Submit again to send it.` }
  })

  on('agent.spawn', async ($, e, next) => {
    const cap = settings.spawnMaxInputUsdPerMTok
    const isGated = settings.spawnGate !== 'off'
    // A failed read must not stop the spawn from being recorded below.
    const model = isGated ? await spawnModel($, e).catch(() => null) : null
    const over = model === null ? null : overSpawnCap(rates, model, cap)
    if (over && settings.spawnGate === 'deny') return { deny: spawnRefusal(over, cap, e.fork) }

    const r = await next(e)
    // An unreadable definition leaves the model unknown until the engine resolves it. The
    // spawn has started by then, so even deny mode can only say so.
    if (isGated && model === null && !r.deny) {
      const late = overSpawnCap(rates, pricedModel(rates, r.model ?? '', e.parentModel) ?? '', cap)
      if (late) $.ui.toast(spawnWarning(late, cap))
    }
    if (!r.deny && r.agentId) {
      await recordSpawn($, {
        agentId: r.agentId,
        description: e.description,
        model: r.model,
        isBackground: e.background,
        jobs: candidateJobs(e.description),
        startedAt: await $.clock.now(),
        finishedAt: 0,
        outcome: '',
        tokens: 0,
        usd: 0,
      })
    }
    return r
  })

  on('ui.render', { component: 'AbovePrompt' }, async ($, e, next) => {
    if (e.props.hasSurvey) return next(e)
    const { value: report = null } = await $.state.get(REPORT)
    const { value: ratesError = null } = await $.state.get(RATES_ERROR)

    const issues = report ? inBand(report.issues) : []
    if (issues.length === 0 && ratesError === null) return next(e)

    const { Box, Button, Text } = $.ui.resolve(e)
    const shown = issues.slice(0, Math.max(1, e.props.maxRows - 1))

    return (
      <Box flexDirection="column">
        {ratesError !== null ? (
          <Text key="rates" color="red" wrap="truncate-end">
            ✖ {ratesError}
          </Text>
        ) : null}
        {shown.map(i => (
          <Box key={`row-${i.id}`} gap={1}>
            <Box flexShrink={1}>
              <Text color={i.level === 'error' ? 'red' : 'yellow'} wrap="truncate-end">
                {i.level === 'error' ? '✖' : '⚠'} {i.title}
              </Text>
            </Box>
            {i.fix !== undefined ? (
              <Button key={`copy-${i.id}`} label="Copy fix" onPress={p => void copyFix($, i.fix ?? '', p.surface)} />
            ) : null}
          </Box>
        ))}
      </Box>
    )
  })

  on('ui.render', { component: 'Pane', requestId: PANE }, async ($, e) => {
    const { Box, Button, Text } = $.ui.resolve(e)
    const { value: tab = 'jobs' } = await $.state.get(TAB)
    const { value: error = null } = await $.state.get(ERROR)
    const now = await $.clock.now()

    const tabButton = (t: Tab, label: string, hotkey: string) => (
      <Button
        key={`tab-${t}`}
        label={label}
        hotkey={hotkey}
        variant={tab === t ? 'primary' : 'secondary'}
        onPress={() => $.clock.after(0, () => void showTab($, t))}
      />
    )
    const { value: spend = NO_SPEND } = await $.state.get(SPEND)
    const header = (
      <Box flexDirection="column">
        <Box gap={1}>
          {tabButton('jobs', 'Jobs', '1')}
          {tabButton('runs', 'Runs', '2')}
          {tabButton('agents', 'Agents', '3')}
          {tabButton('budget', 'Budget', '4')}
        </Box>
        {sessionUsd(spend) > 0 || spend.isPartial ? (
          <Text key="spend" dimColor wrap="truncate-end">
            Session spend {spendStatus(spend, settings.sessionBudgetUsd)} ({spendBreakdown(spend)})
          </Text>
        ) : null}
      </Box>
    )
    const errorLine =
      error !== null ? (
        <Text color="red" wrap="wrap">
          {error}
        </Text>
      ) : null

    if (tab === 'agents') {
      const { value: agents = [] } = await $.state.get(AGENTS)
      const { value: theme = null } = await $.state.get(THEME)
      const shade = shadeOf(theme)
      const hasRoles = agents.some(a => roleOf(a.description) !== null)
      return (
        <Box flexDirection="column">
          {header}
          {agents.length === 0 ? <Text dimColor>No subagents spawned in this session yet.</Text> : null}
          {hasRoles && shade === null ? (
            <Text key="tint-off" dimColor wrap="truncate-end">
              No role tints: theme {theme ?? 'unread'} names no light or dark shade.
            </Text>
          ) : null}
          {agents.map(a => {
            return (
              <Box key={`agent-${a.agentId}`} gap={1} backgroundColor={tintFor(roleOf(a.description), shade)}>
                <Text color={a.finishedAt === 0 ? 'cyan' : a.outcome === 'answer' ? 'green' : 'yellow'}>
                  {a.finishedAt === 0 ? '●' : a.outcome === 'answer' ? '✓' : '◐'}
                </Text>
                <Text wrap="truncate-end">{a.description}</Text>
                <Text dimColor>
                  {[
                    a.model,
                    a.isBackground ? 'background' : '',
                    age(((a.finishedAt || now) - a.startedAt) / 1000),
                    a.tokens ? `${formatTokens(a.tokens)} tokens` : '',
                    a.tokens && a.usd !== null ? formatUsd(a.usd) : '',
                  ]
                    .filter(Boolean)
                    .join(' · ')}
                </Text>
                {a.jobs.length ? (
                  <Button
                    key={`agent-job-${a.agentId}`}
                    plain
                    label={`job ${a.jobs[0]}`}
                    onPress={() => $.clock.after(0, () => void openJob($, a.jobs))}
                  />
                ) : null}
              </Box>
            )
          })}
        </Box>
      )
    }

    if (tab === 'budget') {
      const { value: read = null } = await $.state.get(BUDGET)
      const { value: budgetError = null } = await $.state.get(BUDGET_ERROR)
      const b = read?.budget ?? null

      return (
        <Box flexDirection="column">
          {header}
          {budgetError !== null ? (
            <Text color="red" wrap="wrap">
              {budgetError}
            </Text>
          ) : null}
          {read === null && budgetError === null ? <Text dimColor>reading…</Text> : null}
          {read !== null && b === null ? (
            <Text dimColor>No broker running: nothing holds the build budget.</Text>
          ) : null}
          {b !== null ? (
            <Text key="capacity" bold={b.heldSlots >= b.budgetSlots} wrap="truncate-end">
              {capacityText(b)} held · {age((now - (read?.readAt ?? now)) / 1000)} ago
            </Text>
          ) : null}
          {b !== null && b.holders.length === 0 ? <Text dimColor>No holders.</Text> : null}
          {(b?.holders ?? []).map(holder => (
            <Box key={`holder-${holder.pid}-${holder.target}-${holder.since}`} flexDirection="column">
              <Text color="cyan" wrap="truncate-end">
                ● {holderText(holder, now)}
              </Text>
              <Text dimColor wrap="truncate-end">
                {'  '}
                {[holder.command, holder.dir].filter(Boolean).join(' · ')}
              </Text>
            </Box>
          ))}
          {b?.waiting.length ? <Text bold>Waiting for a seat</Text> : null}
          {(b?.waiting ?? []).map(w => (
            <Text key={`waiting-${w.pid}-${w.target}`} color="yellow" wrap="truncate-end">
              … {waiterText(w, now)}
            </Text>
          ))}
          {b?.refused.length ? <Text bold>Refused on this machine</Text> : null}
          {(b?.refused ?? []).map(r => (
            <Text key={`refused-${r.at}-${r.pid}-${r.target}`} color="red" wrap="truncate-end">
              ✖ {refusalText(r, now)}
              {r.holders.length
                ? ` · held by ${r.holders.map(h => [h.owner, `pid ${h.pid}`].filter(Boolean).join(' ')).join(', ')}`
                : ''}
            </Text>
          ))}
        </Box>
      )
    }

    if (tab === 'runs') {
      const { value: runs = null } = await $.state.get(RUNS)
      return (
        <Box flexDirection="column">
          {header}
          {errorLine}
          {runs === null && error === null ? <Text dimColor>reading…</Text> : null}
          {(runs ?? []).map(r => {
            const running = r.endedAt === 0
            const failed = r.status === 'fail'
            return (
              <Box key={`run-${r.id}`} gap={1}>
                <Text color={running ? 'cyan' : failed ? 'red' : 'green'}>{running ? '●' : failed ? '✗' : '✓'}</Text>
                <Text wrap="truncate-end">magus {r.command}</Text>
                <Text dimColor>
                  {running
                    ? `${age((now - r.startedAt) / 1000)} so far`
                    : `${age((r.endedAt - r.startedAt) / 1000)} · ${age((now - r.endedAt) / 1000)} ago`}
                </Text>
                <Button
                  key={`copy-${r.id}`}
                  plain
                  label={r.id}
                  onPress={p => void $.ui.copy({ text: r.id, surface: p.surface })}
                />
              </Box>
            )
          })}
        </Box>
      )
    }

    const { value: listing = null } = await $.state.get(LISTING)
    const { value: filter = 'live' } = await $.state.get(FILTER)
    const { value: selected = null } = await $.state.get(SELECTED)
    const { value: watching = null } = await $.state.get(WATCHING)
    const { value: watchLines = [] } = await $.state.get(WATCH_LINES)
    const { value: agents = [] } = await $.state.get(AGENTS)

    const lines = listing ? treeLines(listing.rows, filter, now / 1000, new Set(listing.stale)) : []
    const hiddenStale = filter === 'live' && listing ? listing.stale.length : 0
    const shown = lines.slice(0, MAX_LINES)
    const picked = listing?.rows.find(r => r.id === selected) ?? null
    const flags = (id: string): string[] => {
      if (!listing) return []
      const out: string[] = []
      if (listing.overdue.includes(id)) out.push('overdue')
      if (listing.stale.includes(id)) out.push('stale')
      if (listing.orphans.includes(id)) out.push('orphaned')
      const b = listing.blocked.find(x => x.job === id)
      if (b) out.push(`blocked on ${b.on}`)
      if (agents.some(a => a.jobs.includes(id) && a.finishedAt === 0)) out.push('agent running')
      return out
    }

    const filterButton = (f: Filter, label: string, hotkey: string) => (
      <Button
        key={`filter-${f}`}
        label={label}
        hotkey={hotkey}
        variant={filter === f ? 'primary' : 'secondary'}
        onPress={() => void $.state.set(FILTER, f)}
      />
    )

    return (
      <Box flexDirection="column">
        {header}
        <Box gap={1}>
          {filterButton('live', 'Live', 'l')}
          {filterButton('recent', 'Today', 't')}
          {filterButton('all', 'All', 'a')}
          <Text dimColor wrap="truncate-end">
            {listing
              ? [
                  `${lines.length} shown of ${listing.rows.length}`,
                  hiddenStale ? `${hiddenStale} stale hidden` : '',
                  `${age((now - listing.fetchedAt) / 1000)} ago`,
                ]
                  .filter(Boolean)
                  .join(' · ')
              : 'reading…'}
          </Text>
        </Box>
        {errorLine}
        {listing && lines.length === 0 ? (
          <Text dimColor>{filter === 'live' ? 'No live jobs.' : 'No jobs match.'}</Text>
        ) : null}
        {shown.map(({ row, depth, isContext }) => {
          const f = flags(row.id)
          return (
            <Box key={`line-${row.id}`} gap={1}>
              <Text>{'  '.repeat(depth)}</Text>
              <Text color={COLOR[row.state]} dimColor={isContext}>
                {GLYPH[row.state]}
              </Text>
              <Button
                key={`sel-${row.id}`}
                plain
                dimColor={isContext}
                label={leaf(row.id, row.parent)}
                onPress={() => void $.state.set(SELECTED, selected === row.id ? null : row.id)}
              />
              <Text dimColor wrap="truncate-end">
                {[row.state, row.model, row.holder, `${age(now / 1000 - row.updated)} ago`].filter(Boolean).join(' · ')}
              </Text>
              {f.length ? <Text color="yellow">{f.join(' · ')}</Text> : null}
            </Box>
          )
        })}
        {lines.length > shown.length ? (
          <Text dimColor>… {lines.length - shown.length} more; narrow the filter</Text>
        ) : null}
        {picked ? (
          <Box flexDirection="column" marginTop={1} borderStyle="round" paddingX={1}>
            <Text bold wrap="truncate-end">
              {GLYPH[picked.state]} {picked.id}
            </Text>
            {picked.criteria ? <Text wrap="wrap">{picked.criteria}</Text> : null}
            {picked.check ? (
              <Text dimColor wrap="truncate-end">
                check: {picked.check}
              </Text>
            ) : null}
            {picked.writePaths.length ? (
              <Text dimColor wrap="truncate-end">
                writes: {picked.writePaths.slice(0, 6).join(', ')}
                {picked.writePaths.length > 6 ? ` +${picked.writePaths.length - 6}` : ''}
              </Text>
            ) : null}
            {picked.postconditions.length ? (
              <Text dimColor wrap="truncate-end">
                postconditions: {picked.postconditions.join(', ')}
              </Text>
            ) : null}
            {picked.proof || picked.baseVerdict ? (
              <Text dimColor>
                {[picked.proof && `write proof: ${picked.proof}`, picked.baseVerdict && `base: ${picked.baseVerdict}`]
                  .filter(Boolean)
                  .join(' · ')}
              </Text>
            ) : null}
            {picked.endReason ? (
              <Text color="yellow" wrap="wrap">
                ended: {picked.endReason}
              </Text>
            ) : null}
            <Box gap={1}>
              {watching === picked.id ? (
                <Button
                  key="unwatch"
                  label="Stop watching"
                  hotkey="w"
                  onPress={() => void $.state.set(WATCHING, null)}
                />
              ) : (
                <Button
                  key="watch"
                  label="Watch"
                  hotkey="w"
                  onPress={() =>
                    $.clock.after(0, async () => {
                      await $.state.set(WATCHING, picked.id)
                      await $.state.set(WATCH_LINES, [])
                      await loadWatch($)
                    })
                  }
                />
              )}
              <Button
                key="copy-describe"
                label="Copy describe"
                onPress={p => void $.ui.copy({ text: `magus describe job ${picked.id}`, surface: p.surface })}
              />
            </Box>
            {watching === picked.id ? (
              watchLines.length ? (
                watchLines.map((l, i) => (
                  <Text
                    key={`w-${i}`}
                    dimColor={l.outcome !== 'error'}
                    color={l.outcome === 'error' ? 'red' : undefined}
                    wrap="truncate-end"
                  >
                    {new Date(l.at).toLocaleTimeString()} {l.kind} {l.action} {l.preview}
                  </Text>
                ))
              ) : (
                <Text dimColor>No activity recorded under this job yet.</Text>
              )
            ) : null}
          </Box>
        ) : null}
      </Box>
    )
  })
}
