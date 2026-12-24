<script setup lang="ts">
import { API_ROUTES, ROLES, MIN_COOLDOWN, MAX_COOLDOWN } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type { Command, CommandsResponse } from '~/types/commands'

// Editor for the logged-in channel's own custom chat commands
// (nivek.command, scope='channel', kind='custom'). The server scopes every
// request to the session user's channel and does all validation; the limits
// below only mirror it for a friendlier form.

interface CustomCommandDraft {
  trigger: string
  response_tmpl: string
  description: string
  min_role: string
  cooldown_secs: number
  enabled: boolean
}

const MAX_RESPONSE = 500
const MAX_DESCRIPTION = 200

const commands = ref<Command[]>([])
const loading = ref(true)
const error = ref<string | null>(null)
const saving = ref(false)

const blank = (): CustomCommandDraft => ({
  trigger: '',
  response_tmpl: '',
  description: '',
  min_role: 'everyone',
  cooldown_secs: 30,
  enabled: true,
})
const newDraft = reactive<CustomCommandDraft>(blank())

const editingId = ref<number | null>(null)
const editDraft = reactive<CustomCommandDraft>(blank())
const confirmingDelete = ref<number | null>(null)

async function load() {
  loading.value = true
  try {
    const res = await api<CommandsResponse>(API_ROUTES.Secure.GetChannelCommands)
    commands.value = res.commands ?? []
  } catch (err: unknown) {
    console.error('error fetching custom commands: ', err)
    error.value = errorMessage(err, 'Could not load your commands.')
  } finally {
    loading.value = false
  }
}

function payload(d: CustomCommandDraft) {
  return {
    trigger: d.trigger.trim(),
    response_tmpl: d.response_tmpl.trim(),
    description: d.description.trim(),
    min_role: d.min_role,
    cooldown_secs: Math.round(Number(d.cooldown_secs)),
    enabled: d.enabled,
  }
}

async function create() {
  if (saving.value) return
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostCreateChannelCommand, {
      method: 'POST',
      body: payload(newDraft),
    })
    Object.assign(newDraft, blank())
    await load()
  } catch (err: unknown) {
    error.value = errorMessage(err, 'Could not create the command.')
  } finally {
    saving.value = false
  }
}

function startEdit(c: Command) {
  Object.assign(editDraft, {
    trigger: c.trigger,
    response_tmpl: c.response_tmpl ?? '',
    description: c.description,
    min_role: c.min_role,
    // Older rows may have no cooldown; the editor requires one.
    cooldown_secs: Math.max(MIN_COOLDOWN, c.cooldown_secs),
    enabled: c.enabled,
  })
  editingId.value = c.id
  error.value = null
}

async function update(id: number, d: CustomCommandDraft) {
  if (saving.value) return
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.PutUpdateChannelCommand(id), { method: 'PUT', body: payload(d) })
    editingId.value = null
    await load()
  } catch (err: unknown) {
    error.value = errorMessage(err, 'Could not save the command.')
  } finally {
    saving.value = false
  }
}

function toggleEnabled(c: Command) {
  update(c.id, {
    trigger: c.trigger,
    response_tmpl: c.response_tmpl ?? '',
    description: c.description,
    min_role: c.min_role,
    cooldown_secs: Math.max(MIN_COOLDOWN, c.cooldown_secs),
    enabled: !c.enabled,
  })
}

async function remove(id: number) {
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeleteChannelCommand(id), { method: 'DELETE' })
    confirmingDelete.value = null
    await load()
  } catch (err: unknown) {
    error.value = errorMessage(err, 'Could not delete the command.')
  }
}

onMounted(load)
</script>

<template>
  <h2 class="panel-title">Custom Commands</h2>
  <p class="panel-lede">
    Add your own chat commands that reply with a fixed message — a Discord link, socials, a
    schedule. Built-in commands (like <code>!dad</code> or <code>!so</code>) can't be reused as
    triggers.
  </p>
  <p class="panel-note">
    Changes are saved immediately and the bot picks them up the next time you go live.
  </p>

  <p v-if="error" class="error" role="alert">{{ error }}</p>

  <form class="panel-form" @submit.prevent="create()">
    <div class="row-fields">
      <label
        >Trigger
        <input
          v-model="newDraft.trigger"
          class="form-control"
          placeholder="!discord"
          maxlength="26"
          required
        />
      </label>
      <label
        >Who can use it
        <select v-model="newDraft.min_role" class="form-select">
          <option v-for="r in ROLES" :key="r" :value="r">{{ r }}</option>
        </select>
      </label>
      <label
        >Cooldown (s)
        <input
          v-model.number="newDraft.cooldown_secs"
          type="number"
          class="form-control"
          :min="MIN_COOLDOWN"
          :max="MAX_COOLDOWN"
          required
        />
      </label>
    </div>
    <label
      >Response
      <textarea
        v-model="newDraft.response_tmpl"
        class="form-control"
        rows="2"
        :maxlength="MAX_RESPONSE"
        placeholder="Join the Discord: https://discord.gg/..."
        required
      ></textarea>
    </label>
    <label
      >Description (optional)
      <input v-model="newDraft.description" class="form-control" :maxlength="MAX_DESCRIPTION" />
    </label>
    <button type="submit" class="btn btn-primary" :disabled="saving">Add command</button>
  </form>

  <h3 class="section-label">Your commands</h3>
  <p v-if="loading" class="empty">Loading…</p>
  <ul v-else class="item-list cmd-list">
    <li v-if="commands.length === 0" class="empty">No custom commands yet — add one above.</li>

    <li v-for="c in commands" :key="c.id" :class="{ 'is-muted': !c.enabled }">
      <template v-if="editingId !== c.id">
        <div class="cmd-body">
          <div
            ><code class="trigger">{{ c.trigger }}</code>
            <span v-if="!c.enabled" class="badge-soft">disabled</span></div
          >
          <div class="cmd-response">{{ c.response_tmpl }}</div>
          <div class="meta">
            {{ c.min_role }} · {{ c.cooldown_secs }}s cooldown<span v-if="c.description">
              · {{ c.description }}</span
            >
          </div>
        </div>
        <div class="item-actions">
          <button
            type="button"
            class="btn btn-sm btn-secondary"
            :disabled="saving"
            @click="toggleEnabled(c)"
          >
            {{ c.enabled ? 'Disable' : 'Enable' }}
          </button>
          <button type="button" class="btn btn-sm btn-outline-twitch" @click="startEdit(c)">
            Edit
          </button>
          <button
            v-if="confirmingDelete !== c.id"
            type="button"
            class="btn btn-sm btn-danger"
            @click="confirmingDelete = c.id"
          >
            Delete
          </button>
          <template v-else>
            <button type="button" class="btn btn-sm btn-danger" @click="remove(c.id)">
              Yes, delete
            </button>
            <button type="button" class="btn btn-sm btn-secondary" @click="confirmingDelete = null">
              Cancel
            </button>
          </template>
        </div>
      </template>

      <template v-else>
        <form class="cmd-body" @submit.prevent="update(c.id, editDraft)">
          <div class="row-fields">
            <label
              >Trigger
              <input v-model="editDraft.trigger" class="form-control" maxlength="26" required />
            </label>
            <label
              >Who can use it
              <select v-model="editDraft.min_role" class="form-select">
                <option v-for="r in ROLES" :key="r" :value="r">{{ r }}</option>
              </select>
            </label>
            <label
              >Cooldown (s)
              <input
                v-model.number="editDraft.cooldown_secs"
                type="number"
                class="form-control"
                :min="MIN_COOLDOWN"
                :max="MAX_COOLDOWN"
                required
              />
            </label>
          </div>
          <label
            >Response
            <textarea
              v-model="editDraft.response_tmpl"
              class="form-control"
              rows="2"
              :maxlength="MAX_RESPONSE"
              required
            ></textarea>
          </label>
          <label
            >Description (optional)
            <input
              v-model="editDraft.description"
              class="form-control"
              :maxlength="MAX_DESCRIPTION"
            />
          </label>
          <div class="form-check">
            <input
              :id="`cmdEnabled-${c.id}`"
              v-model="editDraft.enabled"
              class="form-check-input"
              type="checkbox"
            />
            <label class="form-check-label" :for="`cmdEnabled-${c.id}`">Enabled</label>
          </div>
          <div class="item-actions mt-2">
            <button type="submit" class="btn btn-sm btn-primary" :disabled="saving">Save</button>
            <button type="button" class="btn btn-sm btn-secondary" @click="editingId = null"
              >Cancel</button
            >
          </div>
        </form>
      </template>
    </li>
  </ul>
</template>

<style scoped>
label {
  display: block;
  margin-bottom: 0.75rem;
}
label > .form-control,
label > .form-select {
  margin-top: 0.25rem;
}
.form-check label {
  display: inline-block;
  margin-bottom: 0;
}
.row-fields {
  display: flex;
  gap: 0.75rem;
  flex-wrap: wrap;
}
.row-fields label {
  flex: 1 1 10rem;
}
.cmd-list {
  max-height: 520px;
}
.cmd-body {
  flex: 1 1 60%;
  min-width: 0;
}
.trigger {
  font-weight: 600;
}
.cmd-response {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
</style>
