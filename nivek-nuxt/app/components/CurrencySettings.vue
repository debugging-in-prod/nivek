<script setup lang="ts">
import {
  API_ROUTES,
  CURRENCY_MAX_AMOUNT,
  CURRENCY_MAX_ODDS,
  CURRENCY_MAX_POINTS_PER_COIN,
  CURRENCY_MAX_REWARD_ID_LEN,
  CURRENCY_MAX_UNIT_NAME_LEN,
  CURRENCY_MIN_ODDS,
} from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import {
  currencySettingsBody,
  payoutMultiplier,
  settingsToDraft,
  validateCurrencyDraft,
} from '~/utils/currency'
import type { CurrencySettingsDraft, CurrencySettingsResponse } from '~/types/currency'

const loading = ref(true)
const saving = ref(false)
const error = ref<string | null>(null)
const saved = ref(false)
const configured = ref(false)
const draft = reactive<CurrencySettingsDraft>({
  unit_name: '',
  start_balance: null,
  slots_bet: null,
  slots_odds: null,
  slots_payout: null,
  slots_enabled: true,
  channel_points_reward_id: '',
  channel_points_per_coin: null,
})

const multiplier = computed(() => payoutMultiplier(draft))
const channelPointsOn = computed(() => draft.channel_points_reward_id.trim() !== '')

function applyResponse(res: CurrencySettingsResponse) {
  Object.assign(draft, settingsToDraft(res.settings))
  configured.value = res.configured
}

async function loadSettings() {
  loading.value = true
  error.value = null
  try {
    applyResponse(await api<CurrencySettingsResponse>(API_ROUTES.Secure.GetCurrencySettings))
  } catch (err: unknown) {
    console.error('loadSettings failed', err)
    error.value = errorMessage(err, "Couldn't load your currency settings.")
  } finally {
    loading.value = false
  }
}

async function updateSettings() {
  saved.value = false
  const problem = validateCurrencyDraft(draft)
  if (problem) {
    error.value = problem
    return
  }
  saving.value = true
  error.value = null
  try {
    applyResponse(
      await api<CurrencySettingsResponse>(API_ROUTES.Secure.PutCurrencySettings, {
        method: 'PUT',
        body: currencySettingsBody(draft),
      }),
    )
    saved.value = true
  } catch (err: unknown) {
    console.error('updateSettings failed', err)
    error.value = errorMessage(err, "Couldn't save your currency settings.")
  } finally {
    saving.value = false
  }
}

onMounted(() => {
  loadSettings()
})
</script>

<template>
  <h4 class="title">Currency &amp; Slots</h4>
  <div>
    <p class="mb-2">
      Your channel's own currency for <code>!slots</code>, <code>!roulette</code>,
      <code>!balance</code>, <code>!refill</code> and <code>!top</code>. Balances belong to your
      channel only. Changes apply to the next command; nothing here posts to chat.
    </p>
    <p v-if="!loading && !configured" class="mb-2 chat-shortcuts">
      You're using the defaults. Save to customise them.
    </p>

    <p v-if="error" class="empty error" role="alert">{{ error }}</p>
    <p v-if="loading" class="empty">Loading…</p>

    <form v-else class="mt-3 py-3" @submit.prevent="updateSettings()" @input="saved = false">
      <div class="form-check form-switch mb-2">
        <input
          id="curEnabled"
          v-model="draft.slots_enabled"
          class="form-check-input"
          type="checkbox"
          role="switch"
          @change="saved = false"
        />
        <label class="form-check-label" for="curEnabled">Slots &amp; roulette enabled</label>
        <div class="meta"
          >When off, <code>!slots</code>, <code>!roulette</code> and <code>!refill</code> do
          nothing.</div
        >
      </div>

      <div class="form-group">
        <label for="curUnit">Currency name</label>
        <input
          id="curUnit"
          v-model="draft.unit_name"
          type="text"
          class="form-control"
          :maxlength="CURRENCY_MAX_UNIT_NAME_LEN"
          placeholder="coins"
          required
        />
      </div>

      <div class="grid">
        <div class="form-group">
          <label for="curStart">Starting balance</label>
          <input
            id="curStart"
            v-model.number="draft.start_balance"
            type="number"
            class="form-control"
            min="0"
            :max="CURRENCY_MAX_AMOUNT"
            step="1"
            required
          />
          <small class="meta">Granted the first time a chatter plays.</small>
        </div>
        <div class="form-group">
          <label for="curBet">Default bet</label>
          <input
            id="curBet"
            v-model.number="draft.slots_bet"
            type="number"
            class="form-control"
            min="1"
            :max="CURRENCY_MAX_AMOUNT"
            step="1"
            required
          />
          <small class="meta">What a bare <code>!slots</code> bets.</small>
        </div>
        <div class="form-group">
          <label for="curOdds">Win odds (1 in N)</label>
          <input
            id="curOdds"
            v-model.number="draft.slots_odds"
            type="number"
            class="form-control"
            :min="CURRENCY_MIN_ODDS"
            :max="CURRENCY_MAX_ODDS"
            step="1"
            required
          />
          <small class="meta">A spin wins 1 time in {{ draft.slots_odds || 'N' }}.</small>
        </div>
        <div class="form-group">
          <label for="curPayout">Payout at the default bet</label>
          <input
            id="curPayout"
            v-model.number="draft.slots_payout"
            type="number"
            class="form-control"
            min="0"
            :max="CURRENCY_MAX_AMOUNT"
            step="1"
            required
          />
          <small class="meta"
            >Gross win<template v-if="multiplier"> ({{ multiplier }} the bet)</template>; custom
            bets pay in proportion.</small
          >
          <small v-if="draft.slots_payout === 0" class="meta warn" role="note"
            >Payout is 0: a winning spin credits nothing.</small
          >
        </div>
      </div>

      <h5 class="subtitle mt-3">Channel points buy {{ draft.unit_name || 'coins' }}</h5>
      <div class="grid">
        <div class="form-group">
          <label for="curReward">Channel points reward id</label>
          <input
            id="curReward"
            v-model="draft.channel_points_reward_id"
            type="text"
            class="form-control"
            :maxlength="CURRENCY_MAX_REWARD_ID_LEN"
            placeholder="blank = off"
          />
          <small class="meta">{{
            channelPointsOn
              ? 'On: redeeming this reward credits the viewer.'
              : 'Off. Paste the id of one of your custom rewards to turn it on.'
          }}</small>
        </div>
        <div class="form-group">
          <label for="curRate">Channel points per {{ draft.unit_name || 'coin' }}</label>
          <input
            id="curRate"
            v-model.number="draft.channel_points_per_coin"
            type="number"
            class="form-control"
            min="1"
            :max="CURRENCY_MAX_POINTS_PER_COIN"
            step="1"
            required
          />
          <small class="meta">Credits floor(reward cost / this); the remainder is dropped.</small>
        </div>
      </div>

      <div class="actions">
        <button type="submit" class="btn btn-primary mt-2" :disabled="saving">Save settings</button>
        <span v-if="saved" class="saved" role="status">saved</span>
      </div>
    </form>
  </div>
</template>

<style scoped>
.title {
  border-bottom: 2px solid var(--nv-c-gray);
}
.subtitle {
  font-size: 1rem;
}
.chat-shortcuts {
  font-size: 0.9rem;
  opacity: 0.85;
}
.form-control {
  background-color: unset;
  border: 1px solid var(--nv-c-gray);
  border-radius: 6px;
  color: unset;
  width: 100%;
}
.form-control::placeholder {
  color: unset;
  font-style: italic;
  opacity: 0.6;
}
.btn.btn-primary {
  background-color: transparent;
  border: 1px solid var(--nv-c-gray);
  color: inherit;
}
form {
  border-top: 2px solid var(--nv-c-gray);
  border-bottom: 2px solid var(--nv-c-gray);
}
.form-group {
  margin-bottom: 0.5rem;
}
.grid {
  display: grid;
  grid-template-columns: repeat(auto-fit, minmax(14rem, 1fr));
  gap: 0 1rem;
}
.empty {
  opacity: 0.6;
  font-style: italic;
}
.empty.error {
  opacity: 1;
  font-style: normal;
  color: var(--nv-c-error-light);
}
.meta {
  font-size: 0.8rem;
  opacity: 0.6;
}
.meta.warn {
  display: block;
  opacity: 1;
  color: var(--nv-c-error-light);
}
.actions {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  gap: 0.35rem;
}
.saved {
  font-size: 0.75rem;
  opacity: 0.7;
  margin-left: 0.4rem;
}
</style>
