import type { NotificationStatus, NotificationSendResult } from '@/types'
import type { ApiCtx } from './core'

// notification domain API methods (split from api.ts by resource boundary; reattached to ApiService via prototype augmentation)
export interface NotificationMethods {
    getNotificationStatus(): Promise<NotificationStatus>
    testNotification(): Promise<{ results: NotificationSendResult[] }>
}

export const notificationMethods: NotificationMethods = {
  async getNotificationStatus(this: ApiCtx): Promise<NotificationStatus> {

    return this.client.get<unknown, NotificationStatus>('/notification/status')
  
  },

  async testNotification(this: ApiCtx): Promise<{ results: NotificationSendResult[] }> {

    return this.client.post<unknown, { results: NotificationSendResult[] }>('/notification/test')
  
  }
}
