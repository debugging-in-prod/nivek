<script setup lang="ts">
import {
  API_ROUTES,
  GOAL_MAX_EFFECT_LEN,
  GOAL_MAX_TARGET,
  GOAL_MAX_TITLE_LEN,
} from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import { contributorName, goalCreateBody, goalPercent, validateGoalDraft } from '~/utils/goal'
import type { GoalDraft, GoalStatusResponse } from '~/types/goal'

const loading = ref(true)
const saving = ref(false)
const error = ref<string | null>(null)
const status = ref<GoalStatusResponse>({ goal: null, top: [] })
const draft = reactive<GoalDraft>({ target: null, effect_key: '', title: '' })
const confirmingCancel = ref(false)

const goal = computed(() => status.value.goal)
const isActive = computed(() => goal.value?.status === 'active')
const percent = computed(() => (goal.value ? goalPercent(goal.value) : 0))

async function loadGoal() {
  loading.value = true
  error.value = null
  try {
    status.value = await api<GoalStatusResponse>(API_ROUTES.Secure.GetGoal)
  } catch (err: unknown) {
    console.error('loadGoal failed', err)
    error.value = errorMessage(err, "Couldn't load your Bits goal.")
  } finally {
    loading.value = false
  }
}

async function createGoal() {
  const problem = validateGoalDraft(draft)
  if (problem) {
    error.value = problem
    return
  }
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.PostGoal, { method: 'POST', body: goalCreateBody(draft) })
    draft.target = null
    draft.effect_key = ''
    draft.title = ''
    await loadGoal()
  } catch (err: unknown) {
    console.error('createGoal failed', err)
    error.value = errorMessage(err, "Couldn't start the goal.")
    // A 409 means a goal is already active: show it.
    await loadGoal()
  } finally {
    saving.value = false
  }
}

async function removeGoal() {
  saving.value = true
  error.value = null
  try {
    await api(API_ROUTES.Secure.DeleteGoal, { method: 'DELETE' })
    confirmingCancel.value = false
    await loadGoal()
  } catch (err: unknown) {
    console.error('removeGoal failed', err)
    error.value = errorMessage(err, "Couldn't cancel the goal.")
    confirmingCancel.value = false
    await loadGoal()
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  loadGoal()
})
</script>

<template>
  <h2 class="panel-title">Bits Goal</h2>
  <ActivityToggle
    activity="goal"
    label="Bits goal"
    on-hint="Bits count toward your goal and mods can use !goal."
    off-hint="Paused: Bits sent now don’t count and the bot ignores !goal. Your goal and its progress are kept."
  />
  <div>
    <p class="panel-lede">
      Set one Bits target for your channel. Every cheer, power-up and Bits extension purchase counts
      toward it, your overlay shows the progress, and the effect fires once when it's reached.
    </p>
    <p class="panel-note">
      Mods can also manage it from chat: <code>!goal</code>,
      <code>!goal 500 chaos Chaos Mode</code> and <code>!goal cancel</code>. Nothing here posts to
      chat.
    </p>

    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <p v-if="loading" class="empty">Loading…</p>

    <div v-else-if="goal" class="current">
      <div class="current-head">
        <strong class="goal-title">{{ goal.title }}</strong>
        <span class="badge-status" :class="goal.status">{{
          isActive ? 'Active' : 'Unlocked'
        }}</span>
        <span class="meta"
          >effect <code>{{ goal.effect_key }}</code></span
        >
      </div>
      <div
        class="progress-track"
        role="progressbar"
        :aria-valuenow="percent"
        aria-valuemin="0"
        aria-valuemax="100"
        :aria-label="`${goal.title} progress`"
      >
        <div class="progress-fill" :style="{ width: `${percent}%` }" />
      </div>
      <div class="meta">
        {{ goal.current.toLocaleString() }} / {{ goal.target.toLocaleString() }} Bits ({{
          percent
        }}%)
      </div>

      <template v-if="isActive">
        <div v-if="status.top.length" class="top">
          <div class="top-head">Top contributors</div>
          <ol>
            <li v-for="c in status.top" :key="c.chatter_twitch_id">
              {{ contributorName(c) }} <span class="meta">{{ c.bits.toLocaleString() }}</span>
            </li>
          </ol>
        </div>
        <div v-else class="meta">No Bits yet.</div>

        <div class="actions">
          <template v-if="!confirmingCancel">
            <button
              class="btn btn-sm btn-danger"
              :disabled="saving"
              @click="confirmingCancel = true"
            >
              Cancel goal
            </button>
          </template>
          <template v-else>
            <span class="meta">Cancel this goal? Bits stop counting toward it.</span>
            <button class="btn btn-sm btn-danger" :disabled="saving" @click="removeGoal"
              >YES</button
            >
            <button class="btn btn-sm btn-secondary" @click="confirmingCancel = false">NO</button>
          </template>
        </div>
      </template>
      <p v-else class="meta">This goal was reached. You can start a new one below.</p>
    </div>
    <p v-else class="empty">No goal is running — start one below.</p>

    <form v-if="!loading && !isActive" class="panel-form" @submit.prevent="createGoal()">
      <div class="form-group">
        <label for="goalTarget">Bits target</label>
        <input
          id="goalTarget"
          v-model.number="draft.target"
          type="number"
          class="form-control"
          min="1"
          :max="GOAL_MAX_TARGET"
          step="1"
          placeholder="500"
          required
        />
      </div>
      <div class="form-group">
        <label for="goalEffect">Effect</label>
        <input
          id="goalEffect"
          v-model="draft.effect_key"
          type="text"
          class="form-control"
          :maxlength="GOAL_MAX_EFFECT_LEN"
          placeholder="chaos"
          required
        />
        <small class="meta">One word: a-z, 0-9, _ or -. Your overlay maps it to an effect.</small>
      </div>
      <div class="form-group">
        <label for="goalTitle">Title</label>
        <input
          id="goalTitle"
          v-model="draft.title"
          type="text"
          class="form-control"
          :maxlength="GOAL_MAX_TITLE_LEN"
          placeholder="Chaos Mode"
          required
        />
      </div>
      <button type="submit" class="btn btn-primary" :disabled="saving">Start goal</button>
    </form>
  </div>
</template>

<style scoped>
.current {
  display: flex;
  flex-direction: column;
  gap: 0.5rem;
  padding: 1rem 1.1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-soft);
}
.current-head {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0.6rem;
}
.goal-title {
  overflow-wrap: anywhere;
}
.badge-status {
  font-size: 0.75rem;
  font-weight: 600;
  color: var(--color-accent);
  border: 1px solid var(--nv-c-green-a50);
  border-radius: 999px;
  padding: 0 0.5rem;
}
.progress-track {
  height: 0.9rem;
  background: var(--color-background-mute);
  border: 1px solid var(--color-border-hover);
  border-radius: 999px;
  overflow: hidden;
}
.progress-fill {
  height: 100%;
  background: var(--color-accent);
  transition: width 0.3s ease;
}
.top-head {
  font-size: 0.9rem;
}
.top ol {
  margin: 0;
  padding-left: 1.25rem;
}
.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.35rem;
  margin-top: 0.35rem;
}
</style>
