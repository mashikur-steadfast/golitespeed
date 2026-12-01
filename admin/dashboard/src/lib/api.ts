export interface MetricsSnapshot {
  uptime_seconds: number
  requests_total: number
  active_connections: number
  bytes_sent: number
  cache_hits: number
  cache_misses: number
  cache_hit_rate: number
  php_requests: number
  php_errors: number
  memory_alloc_mb: number
  goroutines: number
}

export interface CacheStats {
  enabled: boolean
  entries: number
  bytes: number
}

export interface StatsResponse {
  metrics: MetricsSnapshot
  cache: CacheStats
  domains: number
}

export interface DomainSite {
  domain: string
  aliases: string[]
  root: string
  php_version: string
  php_socket: string
  index_files: string[]
  enabled: boolean
}

export interface PHPConfig {
  enabled: boolean
  handler: string
  default_version: string
  timeout_seconds: number
  pool_size: number
  versions: Record<string, { socket: string }>
}

export interface AccessLogEntry {
  timestamp: string
  method: string
  host: string
  path: string
  status: number
  duration_ms: number
  bytes: number
  cache: string
  remote_addr: string
}

const TOKEN_KEY = 'gls_admin_token'

export function getToken(): string {
  return localStorage.getItem(TOKEN_KEY) ?? ''
}

export function setToken(token: string) {
  if (token) {
    localStorage.setItem(TOKEN_KEY, token)
  } else {
    localStorage.removeItem(TOKEN_KEY)
  }
}

async function request<T>(url: string, init?: RequestInit): Promise<T> {
  const token = getToken()
  const headers: Record<string, string> = {
    'Content-Type': 'application/json',
    ...((init?.headers as Record<string, string>) ?? {}),
  }
  if (token) {
    headers.Authorization = `Bearer ${token}`
  }

  const res = await fetch(url, {
    ...init,
    headers,
  })
  if (res.status === 401) {
    setToken('')
    throw new Error('UNAUTHORIZED')
  }
  if (!res.ok) {
    const text = await res.text()
    throw new Error(text || `HTTP ${res.status}`)
  }
  return res.json() as Promise<T>
}

export const api = {
  login: (username: string, password: string) =>
    request<{ token: string; username: string }>('/api/auth/login', {
      method: 'POST',
      body: JSON.stringify({ username, password }),
    }),
  getStats: () => request<StatsResponse>('/api/stats'),
  getDomains: () => request<{ domains: DomainSite[] }>('/api/domains'),
  createDomain: (payload: { domain: string; root: string; php_version: string }) =>
    request<DomainSite>('/api/domains', {
      method: 'POST',
      body: JSON.stringify(payload),
    }),
  deleteDomain: (domain: string) =>
    request<{ deleted: string }>(`/api/domains/${encodeURIComponent(domain)}`, {
      method: 'DELETE',
    }),
  getPHP: () => request<PHPConfig>('/api/php'),
  purgeCache: (domain = '') =>
    request<{ purged: number; domain: string }>('/api/cache/purge', {
      method: 'POST',
      body: JSON.stringify({ domain }),
    }),
  getLogs: () => request<{ entries: AccessLogEntry[] }>('/api/logs'),
}
