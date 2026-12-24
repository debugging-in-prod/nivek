<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type { Promo } from '~/types/promo'

const MIN_MINUTES = 1
const MAX_MINUTES = 1440 // 24h, matches the server-side clamp

const promos = ref<Promo[]>([])
const loading = ref(true)
const error = ref<string | null>(null)

// New-promo form.
const newMessage = ref('')
const newMinutes = ref(30)

// Per-row edit + delete-confirm state, keyed by promo id.
const editing = reactive<Record<number, boolean>>({})
const editMessage = reactive<Record<number, string>>({})
const editMinutes = reactive<Record<number, number>>({})
const confirmingDelete = reactive<Record<number, boolean>>({})

function minutesOf(seconds: number): number {
  return Math.max(MIN_MINUTES, Math.round(seconds / 60))
}

// Human-friendly interval label, e.g. "30m", "1h", "1h 30m".
function intervalLabel(seconds: number): string {
  const mins = Math.round(seconds / 60)
  const h = Math.floor(mins / 60)
  const m = mins % 60
  if (h > 0 && m > 0) return `${h}h ${m}m`
  if (h > 0) return `${h}h`
  return `${m}m`
}

async function getPromos() {
  loading.value = true
  error.value = null
  try {
    promos.value = await api<Promo[]>(API_ROUTES.Secure.GetPromos)
    promos.value.forEach((p) => {
      editing[p.id] = false
      confirmingDelete[p.id] = false
    })
  } catch (err: unknown) {
    console.error('error fetching promos: ', err)
    error.value = errorMessage(err, "Couldn't load your recurring messages.")
  } finally {
    loading.value = false
  }
}

async function addPromo() {
  const message = newMessage.value.trim()
  if (!message) return
  const minutes = clampMinutes(newMinutes.value)
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostCreatePromo, {
      method: 'POST',
      body: { message, interval_seconds: minutes * 60 },
    })
    newMessage.value = ''
    newMinutes.value = 30
    await getPromos()
  } catch (err: unknown) {
    console.error('error creating promo: ', err)
    error.value = errorMessage(err, "Couldn't add the message.")
  }
}

function startEdit(p: Promo) {
  editMessage[p.id] = p.message
  editMinutes[p.id] = minutesOf(p.interval_seconds)
  editing[p.id] = true
}

async function saveEdit(p: Promo) {
  const message = (editMessage[p.id] ?? '').trim()
  if (!message) return
  const minutes = clampMinutes(editMinutes[p.id] ?? minutesOf(p.interval_seconds))
  error.value = null
  try {
    await api(API_ROUTES.Secure.PutUpdatePromo(p.id), {
      method: 'PUT',
      body: { message, interval_seconds: minutes * 60, enabled: p.enabled },
    })
    editing[p.id] = false
    await getPromos()
  } catch (err: unknown) {
    console.error('error updating promo: ', err)
    error.value = errorMessage(err, "Couldn't save the message.")
  }
}

// Flip enabled without entering edit mode; sends the row's current message/interval.
async function toggleEnabled(p: Promo) {
  error.value = null
  try {
    await api(API_ROUTES.Secure.PutUpdatePromo(p.id), {
      method: 'PUT',
      body: {
        message: p.message,
        interval_seconds: p.interval_seconds,
        enabled: !p.enabled,
      },
    })
    await getPromos()
  } catch (err: unknown) {
    console.error('error toggling promo: ', err)
    error.value = errorMessage(
      err,
      p.enabled ? "Couldn't pause the message." : "Couldn't resume the message.",
    )
  }
}

async function removePromo(id: number) {
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeletePromo(id), { method: 'DELETE' })
    await getPromos()
  } catch (err: unknown) {
    console.error('error deleting promo: ', err)
    error.value = errorMessage(err, "Couldn't delete the message.")
  }
}

function clampMinutes(n: number): number {
  if (!Number.isFinite(n)) return MIN_MINUTES
  return Math.min(MAX_MINUTES, Math.max(MIN_MINUTES, Math.round(n)))
}

onMounted(() => {
  getPromos()
})
</script>

<template>
  <h2 class="panel-title">Recurring Messages</h2>
  <p class="panel-lede">
    Set messages the bot re-posts in your chat on a timer while you're live — a Discord link, social
    handles, whatever. You can also add one from chat (broadcaster/mods):
    <code>!newpromo 30m Join my discord! https://discord.gg/...</code>
  </p>
  <p class="panel-note">
    From chat, broadcaster/mods can also manage the most recently updated message without opening
    the dashboard: <code>!newpromo edit-last 20m New text here</code> replaces it, and
    <code>!newpromo delete-last</code> removes it.
  </p>

  <form class="panel-form" @submit.prevent="addPromo()">
    <div class="form-group">
      <label for="promoMessage" class="form-label">Message</label>
      <textarea
        id="promoMessage"
        class="form-control"
        v-model="newMessage"
        rows="2"
        placeholder="Enter the message to repeat"
        maxlength="500"
        required
      ></textarea>
    </div>
    <div class="form-group interval-group">
      <label for="promoMinutes">Every</label>
      <input
        id="promoMinutes"
        type="number"
        class="form-control minutes"
        v-model.number="newMinutes"
        :min="MIN_MINUTES"
        :max="MAX_MINUTES"
      />
      <span>minutes</span>
    </div>
    <button type="submit" class="btn btn-primary">Add message</button>
  </form>

  <h3 class="section-label">Your messages</h3>
  <p v-if="error" class="error" role="alert">{{ error }}</p>
  <p v-if="loading" class="empty">Loading…</p>
  <ul v-else class="item-list promo-list">
    <li v-if="promos.length === 0" class="empty">No recurring messages yet — add one above.</li>

    <li v-for="p in promos" :key="p.id" :class="{ 'is-muted': !p.enabled }">
      <!-- View mode -->
      <template v-if="!editing[p.id]">
        <div class="promo-body">
          <div class="promo-message">{{ p.message }}</div>
          <div class="meta">
            every {{ intervalLabel(p.interval_seconds) }}
            <span v-if="!p.enabled" class="badge-soft">paused</span>
          </div>
        </div>
        <div class="item-actions">
          <button type="button" class="btn btn-sm btn-secondary" @click="toggleEnabled(p)">
            {{ p.enabled ? 'Pause' : 'Resume' }}
          </button>
          <button type="button" class="btn btn-sm btn-outline-twitch" @click="startEdit(p)">
            Edit
          </button>
          <button
            v-if="!confirmingDelete[p.id]"
            type="button"
            class="btn btn-sm btn-danger"
            @click="confirmingDelete[p.id] = true"
          >
            Delete
          </button>
          <template v-else>
            <button type="button" class="btn btn-sm btn-danger" @click="removePromo(p.id)">
              Yes, delete
            </button>
            <button
              type="button"
              class="btn btn-sm btn-secondary"
              @click="confirmingDelete[p.id] = false"
            >
              Cancel
            </button>
          </template>
        </div>
      </template>

      <!-- Edit mode -->
      <template v-else>
        <div class="promo-body">
          <label :for="`promoEdit-${p.id}`" class="sr-only">Message</label>
          <textarea
            :id="`promoEdit-${p.id}`"
            class="form-control"
            v-model="editMessage[p.id]"
            rows="2"
            maxlength="500"
          ></textarea>
          <div class="form-group interval-group mt-2">
            <label :for="`promoEditMinutes-${p.id}`">Every</label>
            <input
              :id="`promoEditMinutes-${p.id}`"
              type="number"
              class="form-control minutes"
              v-model.number="editMinutes[p.id]"
              :min="MIN_MINUTES"
              :max="MAX_MINUTES"
            />
            <span>minutes</span>
          </div>
        </div>
        <div class="item-actions">
          <button type="button" class="btn btn-sm btn-primary" @click="saveEdit(p)">Save</button>
          <button type="button" class="btn btn-sm btn-secondary" @click="editing[p.id] = false">
            Cancel
          </button>
        </div>
      </template>
    </li>
  </ul>
</template>

<style scoped>
.promo-list {
  max-height: 460px;
}
.promo-body {
  flex: 1 1 60%;
  min-width: 0;
}
.promo-message {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.interval-group {
  display: flex;
  align-items: center;
  gap: 0.5rem;
}
.interval-group .minutes {
  width: 6rem;
}
</style>
