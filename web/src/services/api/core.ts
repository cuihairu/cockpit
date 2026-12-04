// API core context: when domain methods are reattached to ApiService via prototype augmentation, the method body
// reaches the shared axios instance through `this.client` (the class in api.ts implements this interface).
import type { AxiosInstance } from 'axios'

export interface ApiCtx {
  client: AxiosInstance
  // Internal helper: cross-calls between cron domain methods (was ApiService.cronUserQuery, private)
  cronUserQuery(user?: string): string
}
