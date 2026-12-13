// Projections and Factory episodes. A Brain-safe bundle lists each exported
// projection of a Factory episode under its own projection id (a
// dual-cadence bundle: one at 15 s, one at 5 s), while the verified ODYS
// records and BrainViews name the Factory episode itself. Both are served on
// the Brain-safe origin; this joins them by the one value they share, the
// sealed BrainView sha256 (an episode summary's origin.brainview_sha256 is a
// verified REPLAY view's sha256). Nothing else is inferred: a projection
// whose view is not a verified REPLAY view has no Factory episode here.
import { useQueries } from '@tanstack/react-query'
import { useMemo } from 'react'
import { getEnvelope, type Envelope, type Schemas } from './client'
import { useODYS } from './hooks'

export interface Projection {
  projection: string
  factoryEpisode: string | null
  brainviewSha: string | null
}

export function useProjections(scope: string, ids: string[]) {
  const summaries = useQueries({
    queries: ids.map((id) => ({
      queryKey: [scope, `/api/v1/brain/episodes/${id}/summary`],
      queryFn: ({ signal }: { signal: AbortSignal }) => getEnvelope<Schemas['Summary']>(`/api/v1/brain/episodes/${id}/summary`, signal),
      staleTime: Infinity,
      gcTime: 30 * 60_000,
      retry: false,
    })),
  })
  const replays = useODYS<Schemas['ODYSBrainViewRef'][]>(scope, '/api/v1/brain/odys/replays')
  const views = replays.data && 'data' in replays.data ? replays.data.data : undefined
  const shas = summaries.map((q) => {
    const env = q.data as Envelope<Schemas['Summary']> | undefined
    return env && 'data' in env ? (env.data.origin?.brainview_sha256 ?? null) : null
  })
  const key = shas.join(',')
  return useMemo(() => {
    const bySha = new Map((views ?? []).map((v) => [v.sha256, v.episode_id]))
    const out = new Map<string, Projection>()
    const sh = key.split(',')
    ids.forEach((id, i) => {
      const sha = sh[i] || null
      out.set(id, { projection: id, brainviewSha: sha, factoryEpisode: sha ? (bySha.get(sha) ?? null) : null })
    })
    return out
  }, [ids, key, views])
}
