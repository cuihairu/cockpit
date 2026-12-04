import type { FirewallStatus } from '@/types'
import type { ApiCtx } from './core'

// firewall domain API methods (split from api.ts by resource boundary; reattached to ApiService via prototype augmentation)
export interface FirewallMethods {
    getFirewallStatus(agentId: string): Promise<FirewallStatus>
}

export const firewallMethods: FirewallMethods = {
  async getFirewallStatus(this: ApiCtx, agentId: string): Promise<FirewallStatus> {

    return this.client.get<unknown, FirewallStatus>(`/agents/${encodeURIComponent(agentId)}/firewall/status`)
  
  }
}
