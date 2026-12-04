import type { NasStatus, NasScanConfig } from '@/types'
import type { ApiCtx } from './core'

// nas domain API methods (split from api.ts by resource boundary; reattached to ApiService via prototype augmentation)
export interface NasMethods {
    getNASStatus(agentId: string): Promise<NasStatus>
    getNASConfig(): Promise<NasScanConfig>
    putNASConfig(scanIntervalSeconds: number, usageWarnPercent?: number): Promise<void>
}

export const nasMethods: NasMethods = {
  async getNASStatus(this: ApiCtx, agentId: string): Promise<NasStatus> {

    return this.client.get<unknown, NasStatus>(`/agents/${encodeURIComponent(agentId)}/nas/status`)
  
  },

  async getNASConfig(this: ApiCtx): Promise<NasScanConfig> {

    return this.client.get<unknown, NasScanConfig>('/nas/config')
  
  },

  async putNASConfig(this: ApiCtx, scanIntervalSeconds: number, usageWarnPercent?: number): Promise<void> {

    await this.client.put('/nas/config', {
      scan_interval_seconds: scanIntervalSeconds,
      usage_warn_percent: usageWarnPercent,
    })
  
  }
}
