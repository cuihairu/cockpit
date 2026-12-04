import { useQuery } from '@tanstack/react-query'
import { HeartbeatBar } from './index'
import { api } from '@/services/api'

// ProbeHeartbeatCell fetches the last N probe rounds for a single target and renders a heartbeat bar
// (fetched per row, acceptable at table-row scale; staleTime cuts duplicate requests on paging/re-render)
export const ProbeHeartbeatCell: React.FC<{
  resourceType: string
  resourceId: string
  limit?: number
}> = ({ resourceType, resourceId, limit = 30 }) => {
  const { data, isLoading } = useQuery({
    queryKey: ['probe-history', resourceType, resourceId],
    queryFn: () => api.getProbeHistory(resourceType, resourceId, limit),
    staleTime: 60_000,
  })
  return <HeartbeatBar results={data?.results ?? []} loading={isLoading} />
}
