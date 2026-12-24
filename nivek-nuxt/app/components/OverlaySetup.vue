<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type {
  CreateOverlayDeviceResponse,
  OverlayDevice,
  OverlayDevicesResponse,
} from '~/types/overlay'

// Guided download, pairing and connection check for the Ridiculous Stream
// overlay. Render it for signed-in users only: every endpoint here acts on the
// session's own account.
//
// Two server-side behaviours drive the design:
//   1. Minting REPLACES: the server revokes the active token and drops any
//      overlay connected on it. So replacing one needs a confirmation.
//   2. The plaintext token exists only in the create response. It cannot be
//      shown again, so the copy step is mandatory.
const POLL_INTERVAL_MS = 10_000

// null while unknown: not loaded yet, or the last load failed.
const devices = ref<OverlayDevice[] | null>(null)
const loadError = ref<string | null>(null)
const busy = ref(false)
const confirming = ref(false)
const token = ref<string | null>(null)
const tokenError = ref<string | null>(null)
const copyState = ref<'idle' | 'copied' | 'failed'>('idle')

const generateButton = ref<HTMLButtonElement | null>(null)
const cancelButton = ref<HTMLButtonElement | null>(null)
const copyButton = ref<HTMLButtonElement | null>(null)

const activeDevice = computed(() => devices.value?.find((d) => !d.revoked_at) ?? null)

const connection = computed(() => {
  if (devices.value === null) {
    return loadError.value
      ? { state: 'unknown', label: 'Status unavailable' }
      : { state: 'checking', label: 'Checking…' }
  }
  return activeDevice.value?.connected
    ? { state: 'connected', label: 'Connected' }
    : { state: 'disconnected', label: 'Disconnected' }
})

const copyStatus = computed(() => {
  if (copyState.value === 'copied') return 'Copied. Now paste it into the overlay.'
  if (copyState.value === 'failed') {
    return 'Your browser blocked copying. Select the token and copy it by hand.'
  }
  return ''
})

// Only the newest request may write, so a slow poll can't undo a later load.
let loadSeq = 0
async function loadDevices(): Promise<void> {
  const seq = ++loadSeq
  try {
    const res = await api<OverlayDevicesResponse>(API_ROUTES.Secure.OverlayDevices)
    if (seq !== loadSeq) return
    devices.value = res.devices ?? []
    loadError.value = null
  } catch (err: unknown) {
    if (seq !== loadSeq) return
    console.error('loadDevices failed', err)
    devices.value = null
    loadError.value = errorMessage(err, "Couldn't check your overlay's connection.")
  }
}

// Asks first whenever a token would be replaced. The device list is refreshed
// before deciding (another tab may have paired one), and if it can't be read we
// ask as well instead of assuming there is nothing to lose.
async function requestToken(): Promise<void> {
  if (busy.value) return
  busy.value = true
  tokenError.value = null
  await loadDevices()
  busy.value = false
  if (devices.value === null || activeDevice.value) {
    confirming.value = true
    await nextTick()
    cancelButton.value?.focus()
    return
  }
  await createToken()
}

async function cancelReplace(): Promise<void> {
  if (busy.value) return
  confirming.value = false
  await nextTick()
  generateButton.value?.focus()
}

async function createToken(): Promise<void> {
  if (busy.value) return
  busy.value = true
  tokenError.value = null
  try {
    // Label is capped at 100 characters server-side; a date stamp is well under.
    const res = await api<CreateOverlayDeviceResponse>(API_ROUTES.Secure.OverlayDevices, {
      method: 'POST',
      body: { label: `Overlay ${new Date().toLocaleDateString()}` },
    })
    token.value = res.token
    copyState.value = 'idle'
    await loadDevices()
  } catch (err: unknown) {
    console.error('createToken failed', err)
    tokenError.value = errorMessage(err, "Couldn't generate a device token. Please try again.")
  } finally {
    busy.value = false
    confirming.value = false
  }
  await nextTick()
  if (tokenError.value) generateButton.value?.focus()
  else copyButton.value?.focus()
}

async function copyToken(): Promise<void> {
  if (!token.value) return
  try {
    await navigator.clipboard.writeText(token.value)
    copyState.value = 'copied'
  } catch {
    // Clipboard can be blocked by permissions; the token stays selectable.
    copyState.value = 'failed'
  }
}

function formatDate(value: string): string {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? 'Unknown' : date.toLocaleString()
}

let pollTimer: ReturnType<typeof setInterval> | undefined
onMounted(() => {
  loadDevices()
  pollTimer = setInterval(() => {
    if (!document.hidden && !busy.value) loadDevices()
  }, POLL_INTERVAL_MS)
})
onBeforeUnmount(() => clearInterval(pollTimer))
</script>

<template>
  <ol class="steps">
    <li class="card-panel step">
      <span class="step-number" aria-hidden="true">1</span>
      <div class="step-body">
        <h3 class="step-title">Download &amp; launch</h3>
        <p>
          Unzip the download, then run <code>RidiculousStream.exe</code> from inside the extracted
          folder. Keep the <code>.dll</code> files next to it.
        </p>
        <a class="btn btn-primary" :href="API_ROUTES.OverlayDownload" download
          >Download for Windows</a
        >
        <p class="note">
          Windows 64-bit, about 52&nbsp;MB. The build isn’t code-signed yet, so Windows may warn you
          before running it.
        </p>
      </div>
    </li>

    <li class="card-panel step">
      <span class="step-number" aria-hidden="true">2</span>
      <div class="step-body">
        <h3 class="step-title">Pair it with your channel</h3>
        <p>
          A device token links the overlay to your channel. Generate one, copy it, and paste it into
          the <strong>Device token</strong> field in the overlay’s config window, then save. Treat
          it like a password and never show it on stream.
        </p>

        <div
          v-if="confirming"
          class="notice"
          role="group"
          aria-labelledby="replace-heading"
          aria-describedby="replace-body"
          @keydown.esc="cancelReplace"
        >
          <p id="replace-heading" class="notice-title">
            {{ activeDevice ? 'Replace your current device token?' : 'Generate a new token?' }}
          </p>
          <p id="replace-body">
            <template v-if="activeDevice">
              The current token stops working right away.
              {{
                activeDevice.connected
                  ? 'Your overlay is connected now and will be disconnected'
                  : 'Any overlay using it will be disconnected'
              }}
              until you paste in the new one.
            </template>
            <template v-else>
              We couldn’t check whether you already have a token. If you do, it stops working right
              away and your overlay will be disconnected until you paste in the new one.
            </template>
          </p>
          <div class="actions">
            <button
              ref="cancelButton"
              type="button"
              class="btn btn-secondary"
              :aria-disabled="busy ? 'true' : undefined"
              @click="cancelReplace"
            >
              {{ activeDevice ? 'Keep current token' : 'Cancel' }}
            </button>
            <button
              type="button"
              class="btn btn-danger"
              :aria-disabled="busy ? 'true' : undefined"
              @click="createToken"
            >
              {{ busy ? 'Generating…' : activeDevice ? 'Replace token' : 'Generate anyway' }}
            </button>
          </div>
        </div>
        <button
          v-else
          ref="generateButton"
          type="button"
          class="btn"
          :class="token ? 'btn-secondary' : 'btn-primary'"
          :aria-disabled="busy ? 'true' : undefined"
          @click="requestToken"
        >
          {{ busy ? 'Working…' : activeDevice ? 'Replace device token' : 'Generate device token' }}
        </button>

        <p v-if="tokenError" class="error" role="alert">{{ tokenError }}</p>

        <div v-if="token" class="token-box">
          <p id="token-note" class="notice-title">
            Copy this now. It’s shown only once and can’t be retrieved later.
          </p>
          <code class="token">{{ token }}</code>
          <div class="actions">
            <button
              ref="copyButton"
              type="button"
              class="btn btn-primary"
              aria-describedby="token-note"
              @click="copyToken"
            >
              {{ copyState === 'copied' ? 'Copied' : 'Copy token' }}
            </button>
            <span
              role="status"
              :class="copyState === 'failed' ? 'error' : 'status-saved copy-status'"
              >{{ copyStatus }}</span
            >
          </div>
        </div>
      </div>
    </li>

    <li class="card-panel step">
      <span class="step-number" aria-hidden="true">3</span>
      <div class="step-body">
        <h3 class="step-title">Check the connection</h3>
        <p>Start the overlay and this updates by itself within a few seconds.</p>
        <p class="connection" role="status">
          <span class="connection-badge" :class="`is-${connection.state}`">
            <span class="dot" aria-hidden="true"></span>{{ connection.label }}
          </span>
        </p>

        <p v-if="loadError" class="error" role="alert">
          {{ loadError }}
          <button type="button" class="btn btn-sm btn-secondary" @click="loadDevices">
            Try again
          </button>
        </p>
        <dl v-else-if="activeDevice" class="device">
          <div>
            <dt>Device</dt>
            <dd>{{ activeDevice.label || 'Overlay' }}</dd>
          </div>
          <div>
            <dt>Paired</dt>
            <dd>{{ formatDate(activeDevice.created_at) }}</dd>
          </div>
          <div>
            <dt>Last connected</dt>
            <dd>
              {{ activeDevice.last_seen_at ? formatDate(activeDevice.last_seen_at) : 'Never' }}
            </dd>
          </div>
        </dl>
        <p v-else-if="devices" class="note">
          No device paired yet. Generate a device token in step 2 first.
        </p>
      </div>
    </li>
  </ol>
</template>

<style scoped>
.steps {
  list-style: none;
  margin: 0;
  padding: 0;
  display: flex;
  flex-direction: column;
  gap: 1rem;
}
.card-panel.step {
  display: flex;
  gap: 1.1rem;
  margin-top: 0;
}
.step-number {
  flex: none;
  display: grid;
  place-items: center;
  width: 2.25rem;
  height: 2.25rem;
  border-radius: 50%;
  border: 1px solid var(--nv-c-green-a50);
  background: var(--color-accent-soft);
  color: var(--color-accent);
  font-weight: 700;
}
.step-body {
  flex: 1 1 auto;
  min-width: 0;
}
.step-body > p {
  max-width: 70ch;
  margin-bottom: 0.9rem;
}
.step-title {
  font-size: 1.2rem;
  font-weight: 600;
  margin: 0.25rem 0 0.5rem;
}
.step-body > .note {
  margin: 0.75rem 0 0;
  color: var(--color-text-muted);
  font-size: 0.9rem;
}
.step-body > .error {
  margin: 0.75rem 0 0;
}
.step-body strong,
.notice-title {
  font-weight: 600;
  color: var(--color-heading);
}
.btn[aria-disabled='true'] {
  cursor: default;
  opacity: 0.55;
}
.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.6rem;
}
.notice {
  max-width: 70ch;
  padding: 1rem 1.1rem;
  border: 1px solid var(--nv-c-amber-a35);
  border-radius: var(--radius-md);
  background: var(--nv-c-amber-a08);
}
.notice p {
  margin-bottom: 0.5rem;
}
.notice .actions {
  margin-top: 0.75rem;
}
.token-box {
  margin-top: 1.25rem;
  padding-top: 1.25rem;
  border-top: 1px solid var(--color-border);
}
.token {
  display: block;
  margin: 0.6rem 0 0.75rem;
  padding: 0.8rem 0.9rem;
  border: 1px solid var(--color-border-hover);
  border-radius: var(--radius-sm);
  background: var(--color-background);
  font-size: 0.95rem;
  overflow-wrap: anywhere;
  user-select: all;
}
.copy-status {
  font-size: 0.9rem;
}
.connection-badge {
  display: inline-flex;
  align-items: center;
  gap: 0.5rem;
  padding: 0.25rem 0.8rem;
  border: 1px solid var(--color-border-hover);
  border-radius: 999px;
  background: var(--color-background-mute);
  color: var(--color-text-muted);
  font-weight: 600;
}
.dot {
  width: 0.6rem;
  height: 0.6rem;
  border: 2px solid currentColor;
  border-radius: 50%;
}
.connection-badge.is-connected {
  border-color: var(--nv-c-green-a50);
  background: var(--color-accent-soft);
  color: var(--color-accent);
}
.connection-badge.is-connected .dot {
  background: currentColor;
}
.device {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(11rem, 1fr));
  gap: 0.75rem 1.5rem;
  margin: 0;
  padding: 0.9rem 1.1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-mute);
}
.device dt {
  color: var(--color-text-muted);
  font-size: 0.82rem;
}
.device dd {
  margin: 0;
  overflow-wrap: anywhere;
}
@media (max-width: 600px) {
  .card-panel.step {
    flex-direction: column;
    gap: 0.6rem;
  }
}
</style>
