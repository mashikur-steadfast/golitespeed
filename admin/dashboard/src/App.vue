<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import {
  Activity,
  Cpu,
  Database,
  Globe,
  HardDrive,
  Moon,
  Plus,
  RefreshCw,
  ScrollText,
  Server,
  Sun,
  Trash2,
  Zap,
} from 'lucide-vue-next'
import Button from '@/components/ui/button/Button.vue'
import Card from '@/components/ui/card/Card.vue'
import CardHeader from '@/components/ui/card/CardHeader.vue'
import CardTitle from '@/components/ui/card/CardTitle.vue'
import CardContent from '@/components/ui/card/CardContent.vue'
import Badge from '@/components/ui/badge/Badge.vue'
import Input from '@/components/ui/input/Input.vue'
import {
  api,
  getToken,
  setToken,
  type AccessLogEntry,
  type DomainSite,
  type PHPConfig,
  type StatsResponse,
} from '@/lib/api'

type Tab = 'overview' | 'domains' | 'php' | 'cache' | 'logs'

const activeTab = ref<Tab>('overview')
const isDark = ref(false)
const loading = ref(false)
const errorMsg = ref('')
const authenticated = ref(Boolean(getToken()))
const loginUser = ref('admin')
const loginPass = ref('')

const stats = ref<StatsResponse | null>(null)
const domains = ref<DomainSite[]>([])
const phpCfg = ref<PHPConfig | null>(null)
const logs = ref<AccessLogEntry[]>([])

const newDomain = ref('')
const newRoot = ref('/var/www/')
const newPHPVersion = ref('8.3')

let timer: number | undefined

const navItems: { id: Tab; label: string; icon: unknown }[] = [
  { id: 'overview', label: 'Overview', icon: Activity },
  { id: 'domains', label: 'Domains', icon: Globe },
  { id: 'php', label: 'PHP Versions', icon: Cpu },
  { id: 'cache', label: 'Page Cache', icon: Zap },
  { id: 'logs', label: 'Access Logs', icon: ScrollText },
]

function toggleTheme() {
  isDark.value = !isDark.value
  document.documentElement.classList.toggle('dark', isDark.value)
}

async function handleLogin() {
  errorMsg.value = ''
  try {
    const res = await api.login(loginUser.value.trim(), loginPass.value)
    setToken(res.token)
    authenticated.value = true
    loginPass.value = ''
    await refreshAll()
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Invalid credentials'
  }
}

function handleLogout() {
  setToken('')
  authenticated.value = false
}

async function refreshAll() {
  if (!authenticated.value) return
  loading.value = true
  errorMsg.value = ''
  try {
    const [s, d, p, l] = await Promise.all([
      api.getStats(),
      api.getDomains(),
      api.getPHP(),
      api.getLogs(),
    ])
    stats.value = s
    domains.value = d.domains ?? []
    phpCfg.value = p
    logs.value = l.entries ?? []
  } catch (err) {
    if (err instanceof Error && err.message === 'UNAUTHORIZED') {
      authenticated.value = false
      return
    }
    errorMsg.value = err instanceof Error ? err.message : 'Failed to connect to GoLiteSpeed API'
  } finally {
    loading.value = false
  }
}

async function handleAddDomain() {
  if (!newDomain.value.trim() || !newRoot.value.trim()) return
  try {
    await api.createDomain({
      domain: newDomain.value.trim(),
      root: newRoot.value.trim(),
      php_version: newPHPVersion.value,
    })
    newDomain.value = ''
    await refreshAll()
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to add domain'
  }
}

async function handleDeleteDomain(domain: string) {
  try {
    await api.deleteDomain(domain)
    await refreshAll()
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to delete domain'
  }
}

async function handlePurgeCache(domain = '') {
  try {
    await api.purgeCache(domain)
    await refreshAll()
  } catch (err) {
    errorMsg.value = err instanceof Error ? err.message : 'Failed to purge cache'
  }
}

function formatBytes(bytes: number): string {
  if (!bytes) return '0 B'
  const units = ['B', 'KB', 'MB', 'GB']
  let i = 0
  let v = bytes
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  return `${v.toFixed(1)} ${units[i]}`
}

const uptimeFormatted = computed(() => {
  const sec = stats.value?.metrics.uptime_seconds ?? 0
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = sec % 60
  return `${h}h ${m}m ${s}s`
})

onMounted(() => {
  refreshAll()
  timer = window.setInterval(refreshAll, 5000)
})

onUnmounted(() => {
  if (timer) window.clearInterval(timer)
})
</script>

<template>
  <div v-if="!authenticated" class="min-h-screen flex items-center justify-center bg-background p-4">
    <Card class="w-full max-w-sm">
      <CardHeader>
        <div class="flex items-center gap-2.5">
          <div class="h-8 w-8 rounded-lg bg-primary text-primary-foreground flex items-center justify-center">
            <Server class="h-4 w-4" />
          </div>
          <div>
            <CardTitle class="text-base">GoLiteSpeed Admin</CardTitle>
            <p class="text-xs text-muted-foreground">Sign in to manage server</p>
          </div>
        </div>
      </CardHeader>
      <CardContent>
        <form class="space-y-3" @submit.prevent="handleLogin">
          <p v-if="errorMsg" class="text-xs text-destructive">{{ errorMsg }}</p>
          <Input v-model="loginUser" placeholder="Username" />
          <Input v-model="loginPass" type="password" placeholder="Password" />
          <Button type="submit" class="w-full">Sign In</Button>
        </form>
      </CardContent>
    </Card>
  </div>

  <div v-else class="min-h-screen flex bg-background text-foreground">
    <!-- Sidebar -->
    <aside class="w-64 border-r bg-card flex flex-col">
      <div class="h-14 px-5 flex items-center gap-2.5 border-b">
        <div class="h-8 w-8 rounded-lg bg-primary text-primary-foreground flex items-center justify-center">
          <Server class="h-4 w-4" />
        </div>
        <div>
          <p class="text-sm font-semibold leading-none">GoLiteSpeed</p>
          <p class="text-xs text-muted-foreground mt-0.5">v0.1 Hosting Panel</p>
        </div>
      </div>

      <nav class="flex-1 p-3 space-y-1">
        <button
          v-for="item in navItems"
          :key="item.id"
          type="button"
          class="w-full flex items-center gap-2.5 px-3 py-2 rounded-md text-sm font-medium transition-colors cursor-pointer"
          :class="
            activeTab === item.id
              ? 'bg-primary text-primary-foreground'
              : 'text-muted-foreground hover:bg-accent hover:text-accent-foreground'
          "
          @click="activeTab = item.id"
        >
          <component :is="item.icon" class="h-4 w-4" />
          <span>{{ item.label }}</span>
        </button>
      </nav>

      <div class="p-3 border-t flex items-center justify-between gap-2">
        <Badge variant="success">Online</Badge>
        <div class="flex items-center gap-1">
          <Button variant="ghost" size="sm" @click="handleLogout">Sign out</Button>
          <Button variant="ghost" size="icon" @click="toggleTheme" title="Toggle theme">
            <Sun v-if="isDark" class="h-4 w-4" />
            <Moon v-else class="h-4 w-4" />
          </Button>
        </div>
      </div>
    </aside>

    <!-- Main Content -->
    <main class="flex-1 flex flex-col min-w-0">
      <header class="h-14 border-b bg-card px-6 flex items-center justify-between">
        <h1 class="text-base font-semibold capitalize">{{ activeTab }}</h1>
        <div class="flex items-center gap-2">
          <Button variant="outline" size="sm" :disabled="loading" @click="refreshAll">
            <RefreshCw class="h-3.5 w-3.5" :class="{ 'animate-spin': loading }" />
            Refresh
          </Button>
        </div>
      </header>

      <div class="p-6 space-y-6 max-w-6xl w-full mx-auto">
        <div
          v-if="errorMsg"
          class="rounded-lg border border-destructive/40 bg-destructive/10 px-4 py-3 text-sm text-destructive"
        >
          {{ errorMsg }}
        </div>

        <!-- OVERVIEW -->
        <section v-if="activeTab === 'overview'" class="space-y-6">
          <div class="grid gap-4 sm:grid-cols-2 lg:grid-cols-4">
            <Card>
              <CardHeader class="pb-2">
                <CardTitle class="text-sm font-medium text-muted-foreground">Total Requests</CardTitle>
              </CardHeader>
              <CardContent>
                <div class="text-2xl font-bold">{{ stats?.metrics.requests_total ?? 0 }}</div>
                <p class="text-xs text-muted-foreground mt-1">
                  Active: {{ stats?.metrics.active_connections ?? 0 }}
                </p>
              </CardContent>
            </Card>

            <Card>
              <CardHeader class="pb-2">
                <CardTitle class="text-sm font-medium text-muted-foreground">Cache Hit Rate</CardTitle>
              </CardHeader>
              <CardContent>
                <div class="text-2xl font-bold">
                  {{ (stats?.metrics.cache_hit_rate ?? 0).toFixed(1) }}%
                </div>
                <p class="text-xs text-muted-foreground mt-1">
                  {{ stats?.metrics.cache_hits ?? 0 }} hits / {{ stats?.metrics.cache_misses ?? 0 }} misses
                </p>
              </CardContent>
            </Card>

            <Card>
              <CardHeader class="pb-2">
                <CardTitle class="text-sm font-medium text-muted-foreground">PHP Requests</CardTitle>
              </CardHeader>
              <CardContent>
                <div class="text-2xl font-bold">{{ stats?.metrics.php_requests ?? 0 }}</div>
                <p class="text-xs text-muted-foreground mt-1">
                  Errors: {{ stats?.metrics.php_errors ?? 0 }}
                </p>
              </CardContent>
            </Card>

            <Card>
              <CardHeader class="pb-2">
                <CardTitle class="text-sm font-medium text-muted-foreground">Go Memory & Uptime</CardTitle>
              </CardHeader>
              <CardContent>
                <div class="text-2xl font-bold">
                  {{ (stats?.metrics.memory_alloc_mb ?? 0).toFixed(1) }} MB
                </div>
                <p class="text-xs text-muted-foreground mt-1">
                  Uptime: {{ uptimeFormatted }} · {{ stats?.metrics.goroutines ?? 0 }} goroutines
                </p>
              </CardContent>
            </Card>
          </div>

          <Card>
            <CardHeader>
              <CardTitle>Active Virtual Hosts ({{ domains.length }})</CardTitle>
            </CardHeader>
            <CardContent>
              <div class="divide-y">
                <div
                  v-for="d in domains"
                  :key="d.domain"
                  class="py-3 flex items-center justify-between gap-4 text-sm"
                >
                  <div>
                    <p class="font-medium">{{ d.domain }}</p>
                    <p class="text-xs text-muted-foreground">{{ d.root }}</p>
                  </div>
                  <div class="flex items-center gap-2">
                    <Badge variant="secondary">PHP {{ d.php_version }}</Badge>
                    <Badge :variant="d.enabled ? 'success' : 'outline'">
                      {{ d.enabled ? 'Enabled' : 'Disabled' }}
                    </Badge>
                  </div>
                </div>
                <p v-if="domains.length === 0" class="py-4 text-sm text-muted-foreground">
                  No virtual hosts configured.
                </p>
              </div>
            </CardContent>
          </Card>
        </section>

        <!-- DOMAINS -->
        <section v-if="activeTab === 'domains'" class="space-y-6">
          <Card>
            <CardHeader>
              <CardTitle>Add Virtual Host</CardTitle>
            </CardHeader>
            <CardContent>
              <form class="grid gap-3 sm:grid-cols-4" @submit.prevent="handleAddDomain">
                <Input v-model="newDomain" placeholder="example.com" />
                <Input v-model="newRoot" placeholder="/var/www/example.com" />
                <Input v-model="newPHPVersion" placeholder="8.3" />
                <Button type="submit">
                  <Plus class="h-4 w-4" />
                  Add Domain
                </Button>
              </form>
            </CardContent>
          </Card>

          <Card>
            <CardHeader>
              <CardTitle>Configured Domains</CardTitle>
            </CardHeader>
            <CardContent>
              <div class="divide-y">
                <div
                  v-for="d in domains"
                  :key="d.domain"
                  class="py-3 flex items-center justify-between gap-4 text-sm"
                >
                  <div class="min-w-0">
                    <p class="font-medium truncate">{{ d.domain }}</p>
                    <p class="text-xs text-muted-foreground truncate">
                      Root: {{ d.root }} · Socket: {{ d.php_socket || 'default' }}
                    </p>
                  </div>
                  <div class="flex items-center gap-2 shrink-0">
                    <Badge variant="secondary">PHP {{ d.php_version }}</Badge>
                    <Button variant="outline" size="sm" @click="handlePurgeCache(d.domain)">
                      Purge Cache
                    </Button>
                    <Button variant="destructive" size="icon" @click="handleDeleteDomain(d.domain)">
                      <Trash2 class="h-4 w-4" />
                    </Button>
                  </div>
                </div>
              </div>
            </CardContent>
          </Card>
        </section>

        <!-- PHP -->
        <section v-if="activeTab === 'php'" class="space-y-6">
          <Card>
            <CardHeader>
              <CardTitle>PHP Handler Configuration</CardTitle>
            </CardHeader>
            <CardContent class="space-y-4 text-sm">
              <div class="grid gap-4 sm:grid-cols-3">
                <div class="rounded-lg border p-3">
                  <p class="text-xs text-muted-foreground">Handler</p>
                  <p class="font-semibold mt-1 uppercase">{{ phpCfg?.handler ?? 'lsapi' }}</p>
                </div>
                <div class="rounded-lg border p-3">
                  <p class="text-xs text-muted-foreground">Default Version</p>
                  <p class="font-semibold mt-1">PHP {{ phpCfg?.default_version ?? '8.3' }}</p>
                </div>
                <div class="rounded-lg border p-3">
                  <p class="text-xs text-muted-foreground">Pool Size / Timeout</p>
                  <p class="font-semibold mt-1">
                    {{ phpCfg?.pool_size ?? 32 }} conns · {{ phpCfg?.timeout_seconds ?? 30 }}s
                  </p>
                </div>
              </div>

              <div class="divide-y border rounded-lg">
                <div
                  v-for="(ver, key) in phpCfg?.versions ?? {}"
                  :key="key"
                  class="px-4 py-3 flex items-center justify-between"
                >
                  <span class="font-medium">PHP {{ key }}</span>
                  <code class="text-xs bg-muted px-2 py-1 rounded">{{ ver.socket }}</code>
                </div>
              </div>
            </CardContent>
          </Card>
        </section>

        <!-- CACHE -->
        <section v-if="activeTab === 'cache'" class="space-y-6">
          <Card>
            <CardHeader class="flex flex-row items-center justify-between">
              <CardTitle>Full-Page Cache</CardTitle>
              <Button variant="destructive" size="sm" @click="handlePurgeCache('')">
                <Database class="h-4 w-4" />
                Purge All Cache
              </Button>
            </CardHeader>
            <CardContent class="grid gap-4 sm:grid-cols-3 text-sm">
              <div class="rounded-lg border p-4">
                <p class="text-xs text-muted-foreground">Status</p>
                <p class="text-lg font-semibold mt-1">
                  {{ stats?.cache.enabled ? 'Enabled' : 'Disabled' }}
                </p>
              </div>
              <div class="rounded-lg border p-4">
                <p class="text-xs text-muted-foreground">Cached Pages</p>
                <p class="text-lg font-semibold mt-1">{{ stats?.cache.entries ?? 0 }}</p>
              </div>
              <div class="rounded-lg border p-4">
                <p class="text-xs text-muted-foreground">Memory Used</p>
                <p class="text-lg font-semibold mt-1">
                  {{ formatBytes(stats?.cache.bytes ?? 0) }}
                </p>
              </div>
            </CardContent>
          </Card>
        </section>

        <!-- LOGS -->
        <section v-if="activeTab === 'logs'" class="space-y-6">
          <Card>
            <CardHeader>
              <CardTitle>Recent Access Logs</CardTitle>
            </CardHeader>
            <CardContent>
              <div class="overflow-x-auto">
                <table class="w-full text-xs text-left">
                  <thead class="border-b text-muted-foreground">
                    <tr>
                      <th class="py-2 pr-3">Method</th>
                      <th class="py-2 pr-3">Host</th>
                      <th class="py-2 pr-3">Path</th>
                      <th class="py-2 pr-3">Status</th>
                      <th class="py-2 pr-3">Cache</th>
                      <th class="py-2 pr-3">Latency</th>
                    </tr>
                  </thead>
                  <tbody class="divide-y">
                    <tr v-for="(entry, idx) in logs" :key="idx">
                      <td class="py-2 pr-3 font-medium">{{ entry.method }}</td>
                      <td class="py-2 pr-3">{{ entry.host }}</td>
                      <td class="py-2 pr-3 font-mono">{{ entry.path }}</td>
                      <td class="py-2 pr-3">
                        <Badge :variant="entry.status < 400 ? 'success' : 'destructive'">
                          {{ entry.status }}
                        </Badge>
                      </td>
                      <td class="py-2 pr-3">
                        <Badge variant="outline">{{ entry.cache }}</Badge>
                      </td>
                      <td class="py-2 pr-3">{{ entry.duration_ms.toFixed(2) }} ms</td>
                    </tr>
                  </tbody>
                </table>
                <p v-if="logs.length === 0" class="py-6 text-center text-sm text-muted-foreground">
                  No requests recorded yet.
                </p>
              </div>
            </CardContent>
          </Card>
        </section>
      </div>
    </main>
  </div>
</template>
