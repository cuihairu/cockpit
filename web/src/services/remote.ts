import axios from 'axios'
import { logger } from '@/utils/logger'

export type RemoteProtocol = 'ssh' | 'rdp' | 'vnc' | 'telnet'

export interface RemoteTicketRequest {
  agentId: string
  host: string
  port: number
  protocol: RemoteProtocol
  username?: string
  password?: string
  /** SSH PEM private key (takes precedence over password) */
  privateKey?: string
  domain?: string
  width?: number
  height?: number
  /** Connect with vault-saved credentials (server injects missing fields; browser holds zero credentials) */
  useSaved?: boolean
}

export interface RemoteTicket {
  ticket: string
  expiresAt: string
}

export interface RemoteSession {
  id: string
  agentId: string
  userId: string
  username: string
  protocol: RemoteProtocol
  host: string
  port: number
  status: 'pending' | 'connected' | 'closed' | 'failed'
  error?: string
  createdAt: string
  updatedAt: string
  closedAt?: string
}

export interface CreateRemoteSessionRequest {
  agentId: string
  protocol: RemoteProtocol
  host: string
  port: number
}

const remoteClient = axios.create({
  baseURL: '/api/remote',
  timeout: 30000,
  headers: {
    'Content-Type': 'application/json',
  },
})

remoteClient.interceptors.request.use(
  (config) => {
    const token = localStorage.getItem('token')
    if (token) {
      config.headers.Authorization = `Bearer ${token}`
    }
    return config
  },
  (error) => Promise.reject(error)
)

remoteClient.interceptors.response.use(
  (response) => response.data,
  (error) => {
    // A 401 on /vault/ = secondary verification missing/expired (just re-verify), not login
    // session expiry; must not redirect to the login page
    const isVaultPath = typeof error.config?.url === 'string' && error.config.url.includes('/vault/')
    if (error.response?.status === 401 && !isVaultPath) {
      localStorage.removeItem('token')
      localStorage.removeItem('username')
      window.location.href = '/login'
    }
    logger.error('Remote API Error:', error)
    return Promise.reject(error)
  }
)

export async function createRemoteTicket(params: RemoteTicketRequest): Promise<RemoteTicket> {
  const response = await remoteClient.post<unknown, { ticket: string; expires_at: string }>('/tickets', {
    agent_id: params.agentId,
    host: params.host,
    port: params.port,
    protocol: params.protocol,
    username: params.username,
    password: params.password,
    private_key: params.privateKey,
    domain: params.domain,
    width: params.width,
    height: params.height,
    use_saved: params.useSaved,
  })

  return {
    ticket: response.ticket,
    expiresAt: response.expires_at,
  }
}

export async function getRemoteSessions(): Promise<RemoteSession[]> {
  const response = await remoteClient.get<unknown, { data: RemoteSession[] }>('/sessions')
  return response.data
}

export async function createRemoteSession(data: CreateRemoteSessionRequest): Promise<RemoteSession> {
  return remoteClient.post<unknown, RemoteSession>('/sessions', data)
}

export async function getRemoteSession(id: string): Promise<RemoteSession> {
  return remoteClient.get<unknown, RemoteSession>(`/sessions/${id}`)
}

export async function deleteRemoteSession(id: string): Promise<void> {
  return remoteClient.delete(`/sessions/${id}`)
}

// ============ Credential vault (Aliyun Workbench password-box mode) ============
// Plaintext password/private key is uploaded only once in the save request; connections afterwards
// use use_saved with server-side injection; the list returns metadata only. Management operations (save/delete) require a vault token issued by secondary verification.

export interface VaultCredentialMeta {
  id: string
  agentId: string
  host: string
  port: number
  protocol: RemoteProtocol
  username: string
  domain?: string
  hasPassword: boolean
  hasPrivateKey: boolean
  updatedAt: string
}

export interface SaveVaultCredentialParams {
  agentId: string
  host: string
  port: number
  protocol: RemoteProtocol
  username?: string
  password?: string
  privateKey?: string
  domain?: string
}

// The vault token lives only in module memory: refresh/close invalidates it and secondary verification starts over
let vaultTokenValue = ''

export function hasVaultToken(): boolean {
  return vaultTokenValue !== ''
}

function vaultHeaders(): Record<string, string> {
  return vaultTokenValue ? { 'X-Vault-Token': vaultTokenValue } : {}
}

/** Secondary verification (login password or TOTP one-time code); records the vault token automatically on success */
export async function verifyVault(params: {
  password?: string
  totpCode?: string
}): Promise<{ token: string; expiresAt: string }> {
  const resp = await remoteClient.post<unknown, { token: string; expires_at: string }>(
    '/vault/verify',
    { password: params.password, totp_code: params.totpCode },
  )
  vaultTokenValue = resp.token
  return { token: resp.token, expiresAt: resp.expires_at }
}

/** List of saved credential metadata (no plaintext; used to probe one-click-connect availability when the dialog opens) */
export async function listVaultCredentials(): Promise<VaultCredentialMeta[]> {
  const resp = await remoteClient.get<unknown, { data: VaultCredentialMeta[] }>('/vault/credentials')
  return resp.data ?? []
}

/** Save/update a credential (requires verifyVault first; overwrites the same target) */
export async function saveVaultCredential(params: SaveVaultCredentialParams): Promise<void> {
  await remoteClient.put(
    '/vault/credentials',
    {
      agent_id: params.agentId,
      host: params.host,
      port: params.port,
      protocol: params.protocol,
      username: params.username,
      password: params.password,
      private_key: params.privateKey,
      domain: params.domain,
    },
    { headers: vaultHeaders() },
  )
}

/** Delete one saved credential (requires verifyVault first) */
export async function deleteVaultCredential(id: string): Promise<void> {
  await remoteClient.delete(`/vault/credentials/${id}`, { headers: vaultHeaders() })
}
