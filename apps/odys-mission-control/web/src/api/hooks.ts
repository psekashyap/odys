import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { APPROVALS_ROUTE, LIVE_EPISODE_ROUTE, getEnvelope, getMeta, type Envelope, type Schemas } from './client'

// Envelopes are immutable per bundle, so cached data never goes stale; the
// query key always includes the server kind so roles never share entries.
const forever = { staleTime: Infinity, gcTime: 30 * 60_000, retry: false } as const

function useEnv<T>(route: string | null, scope: string, keep = false) {
  return useQuery<Envelope<T>>({
    queryKey: [scope, route],
    queryFn: ({ signal }) => getEnvelope<T>(route as string, signal),
    enabled: route !== null,
    // cursor-windowed queries keep showing the previous window while the
    // next one loads, instead of flashing a loading state on every step
    placeholderData: keep ? keepPreviousData : undefined,
    ...forever,
  })
}

// cursorWindow is the ±30 s window around the cursor, snapped to 30 s, so
// scrubbing step by step (15 s) refetches at most every other step.
export function cursorWindow(cursor: number, duration?: number): { from: number; to: number } {
  const from = Math.max(0, Math.floor(cursor / 30) * 30 - 30)
  const to = duration !== undefined ? Math.min(duration, from + 90) : from + 90
  return { from, to }
}

export const useMeta = () => useQuery({ queryKey: ['meta'], queryFn: getMeta, staleTime: 30_000, retry: false })

const ep = (id: string | null, rest: string) => (id ? `/api/v1/brain/episodes/${id}${rest}` : null)

export const useEpisodes = (scope: string) => useEnv<Schemas['EpisodeList']>('/api/v1/brain/episodes', scope)
export const useSummary = (scope: string, id: string | null) => useEnv<Schemas['Summary']>(ep(id, '/summary'), scope)
export const useTopology = (scope: string, id: string | null) => useEnv<Schemas['Topology']>(ep(id, '/topology'), scope)
export const useHealth = (scope: string, id: string | null) => useEnv<Schemas['Health']>(ep(id, '/health'), scope)
export const useQuality = (scope: string, id: string | null) => useEnv<Schemas['Quality']>(ep(id, '/quality'), scope)
export const useKubernetes = (scope: string, id: string | null) => useEnv<Schemas['KubernetesView']>(ep(id, '/kubernetes'), scope)

export const useLogs = (scope: string, id: string | null, q: { from: number; to: number; service?: string | null }) =>
  useEnv<Schemas['LogPage']>(
    ep(id, `/logs?from_s=${q.from.toFixed(3)}&to_s=${q.to.toFixed(3)}&limit=1000${q.service ? `&service=${q.service}` : ''}`),
    scope,
    true,
  )

// useLogAt reads the records of one service around one instant: enough to
// resolve a selected or deep-linked log record (G4.5).
export const useLogAt = (scope: string, id: string | null, at: { t: number; service: string } | null) =>
  useEnv<Schemas['LogPage']>(
    at ? ep(id, `/logs?from_s=${Math.max(0, at.t - 0.001).toFixed(3)}&to_s=${(at.t + 0.002).toFixed(3)}&limit=200&service=${at.service}`) : null,
    scope,
  )

export const useSpans = (scope: string, id: string | null, q: { from: number; to: number; service?: string | null }) =>
  useEnv<Schemas['SpanPage']>(
    ep(id, `/spans?from_s=${q.from.toFixed(3)}&to_s=${q.to.toFixed(3)}&limit=2000${q.service ? `&service=${q.service}` : ''}`),
    scope,
    true,
  )

export const useTrace = (scope: string, id: string | null, trace: string | null) =>
  useEnv<Schemas['SpanPage']>(trace ? ep(id, `/traces/${trace}`) : null, scope)

// ODYS contract records (both servers): verified records, labelled REPLAY,
// SHADOW or SYNTHETIC by the server.
export const useODYS = <T,>(scope: string, route: string | null) => useEnv<T>(route, scope)

export const useCapability = (scope: string, route: string | null) => useEnv<never>(route, scope)

// The live remediation state (LIVE): read by the server when the request
// arrives, so it is polled and never cached as immutable.
const live = { staleTime: 0, gcTime: 60_000, retry: false, refetchInterval: 5_000, refetchOnWindowFocus: true } as const
export const useApprovals = (scope: string) =>
  useQuery<Envelope<Schemas['ODYSApprovalSet']>>({
    queryKey: [scope, APPROVALS_ROUTE],
    queryFn: ({ signal }) => getEnvelope<Schemas['ODYSApprovalSet']>(APPROVALS_ROUTE, signal),
    ...live,
  })
// The live records (LIVE_NOT_VERIFIED: the live loop's observations and the governed operations) are read again by
// the server while an episode runs, so they are polled like the live remediation state.
export const useLiveRecords = <T,>(scope: string, route: string) =>
  useQuery<Envelope<T>>({
    queryKey: [scope, route],
    queryFn: ({ signal }) => getEnvelope<T>(route, signal),
    ...live,
  })
export const liveEpisodeRoute = (episode: string | null) =>
  episode ? `${LIVE_EPISODE_ROUTE}?episode=${encodeURIComponent(episode)}` : LIVE_EPISODE_ROUTE
export const useLiveEpisode = (scope: string, episode: string | null) =>
  useQuery<Envelope<Schemas['ODYSLiveRemediationSet']>>({
    queryKey: [scope, liveEpisodeRoute(episode)],
    queryFn: ({ signal }) => getEnvelope<Schemas['ODYSLiveRemediationSet']>(liveEpisodeRoute(episode), signal),
    ...live,
  })

// Evaluator plane: only ever enabled on an authenticated evaluator server.
export const useCatalogue = (enabled: boolean) => useEnv<Schemas['Catalogue']>(enabled ? '/api/v1/evaluator/catalogue' : null, 'evaluator')
export const useCases = (enabled: boolean) => useEnv<Schemas['CaseList']>(enabled ? '/api/v1/evaluator/cases' : null, 'evaluator')
export const useProvenance = (enabled: boolean) => useEnv<Schemas['Provenance']>(enabled ? '/api/v1/evaluator/provenance' : null, 'evaluator')
export const useTruth = (enabled: boolean, id: string | null) =>
  useEnv<Schemas['TruthView']>(enabled && id ? `/api/v1/evaluator/episodes/${id}/truth` : null, 'evaluator')
export const useWorld = (enabled: boolean, id: string | null) =>
  useEnv<Schemas['World']>(enabled && id ? `/api/v1/evaluator/episodes/${id}/world` : null, 'evaluator')
// FACTORY_V2_EPISODE truth and evaluation of one episode (evaluator only;
// UNAVAILABLE for any other bundle).
export const useFactoryEpisode = (enabled: boolean, id: string | null) =>
  useEnv<Schemas['FactoryEpisodeView']>(enabled && id ? `/api/v1/evaluator/episodes/${id}/factory` : null, 'evaluator')
export const useEvaluatorRoute = (enabled: boolean, route: string) => useEnv<never>(enabled ? route : null, 'evaluator')

// G2 scientific records of one episode, and one case record (evaluator only).
export const useRecord = <T,>(enabled: boolean, id: string | null, kind: 'q01' | 'dq' | 'phases' | 'metrics' | 'guard') =>
  useEnv<T>(enabled && id ? `/api/v1/evaluator/episodes/${id}/${kind}` : null, 'evaluator')
export const useCaseRecord = (enabled: boolean, caseID: string | null | undefined) =>
  useEnv<Schemas['CaseRecord']>(enabled && caseID ? `/api/v1/evaluator/cases/${caseID}` : null, 'evaluator')
