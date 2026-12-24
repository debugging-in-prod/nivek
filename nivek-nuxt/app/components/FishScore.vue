<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { errorMessage } from '~/utils/errorMessage'
import type { Fish, FishScoresResponse } from '~/types/fishing'

const expandedRows = ref<Record<string | number, boolean>>({})

function toggleRow(id: string | number) {
  expandedRows.value[id] = !expandedRows.value[id]
}

const fishScores = ref<FishScoresResponse>({
  as_channel: [],
  as_chatter: [],
})

const loading = ref(true)
const error = ref<string | null>(null)

async function getFishScore() {
  loading.value = true
  error.value = null
  try {
    fishScores.value = await api<FishScoresResponse>(API_ROUTES.Secure.GetFishScore)
  } catch (err: unknown) {
    console.error('error fetching fish score: ', err)
    error.value = errorMessage(err, "Couldn't load fishing scores.")
  } finally {
    loading.value = false
  }
}

function groupFishByName(fish: Fish[]) {
  if (!fish?.length) return []

  const grouped: Record<string, { count: number; value: number; scarcity: number }> = {}

  fish.forEach((f) => {
    if (!grouped[f.name]) {
      grouped[f.name] = {
        count: 0,
        value: f.value,
        scarcity: f.scarcity,
      }
    }
    grouped[f.name]!.count++
  })

  return grouped
}

onMounted(() => {
  getFishScore()
})
</script>

<template>
  <h2 class="panel-title">Fishing</h2>
  <ActivityToggle
    activity="fishing"
    label="Fishing"
    on-hint="Your chat can use !fish."
    off-hint="Paused: the bot ignores !fish. All scores are kept."
  />
  <p class="panel-lede">Fishing scores from your chat, and from you fishing in other chats.</p>

  <p v-if="loading" class="empty">Loading…</p>
  <p v-else-if="error" class="error" role="alert">{{ error }}</p>

  <!-- Loop over both As Channel and As Chatter -->
  <template v-else>
    <section v-for="(fishScoresGroup, key) in fishScores" :key="key" class="fishermen">
      <h3 class="section-label">{{
        key === 'as_channel' ? 'Fishermen in your chat 🎣' : 'You fishing in chats 🎣🐟'
      }}</h3>

      <p v-if="fishScoresGroup.length === 0" class="empty">No fishing yet.</p>
      <ul v-else class="item-list fisher-list">
        <li v-for="fishScore in fishScoresGroup" :key="fishScore.id" class="fisher">
          <button
            type="button"
            class="fisher-toggle"
            :aria-expanded="expandedRows[fishScore.id] ? 'true' : 'false'"
            :aria-controls="`fish-${key}-${fishScore.id}`"
            @click="toggleRow(fishScore.id)"
          >
            <span class="fisher-who">
              <strong>{{ fishScore.chattername }}</strong>
              <span class="meta"
                >fishing in <span class="green">#{{ fishScore.channelname }}</span></span
              >
            </span>
            <span class="fisher-score">Score: {{ fishScore.score }}</span>
          </button>

          <div
            v-show="expandedRows[fishScore.id]"
            :id="`fish-${key}-${fishScore.id}`"
            class="table-responsive fisher-detail"
          >
            <table class="table table-sm align-middle fish-table">
              <thead>
                <tr>
                  <th scope="col">Fish</th>
                  <th scope="col" class="text-center">Qty</th>
                  <th scope="col" class="text-center">Value</th>
                  <th scope="col" class="text-center">Total points</th>
                  <th scope="col">Rarity</th>
                </tr>
              </thead>
              <tbody>
                <tr v-for="(groupedFish, name) in groupFishByName(fishScore.fish)" :key="name">
                  <td>{{ name }}</td>
                  <td class="text-center">
                    <span class="badge-soft accent">×{{ groupedFish.count }}</span>
                  </td>
                  <td class="text-center">{{ groupedFish.value }} pts</td>
                  <td class="text-center fw-bold green">
                    {{ groupedFish.count * groupedFish.value }}
                  </td>
                  <td>{{ groupedFish.scarcity }}</td>
                </tr>
                <tr v-if="Object.keys(groupFishByName(fishScore.fish)).length === 0">
                  <td colspan="5" class="text-center empty py-3">
                    No fish caught yet. Time to cast a line!
                  </td>
                </tr>
              </tbody>
              <tfoot>
                <tr>
                  <th colspan="3" scope="row">Grand total</th>
                  <th class="text-center green">{{ fishScore.score }}</th>
                  <th></th>
                </tr>
              </tfoot>
            </table>
          </div>
        </li>
      </ul>
    </section>
  </template>
</template>

<style scoped>
.fisher-list > li.fisher {
  display: block;
  padding: 0;
}
.fisher-toggle {
  display: flex;
  justify-content: space-between;
  align-items: center;
  flex-wrap: wrap;
  gap: 0.5rem 1rem;
  width: 100%;
  padding: 0.8rem 1rem;
  border: 0;
  background: transparent;
  color: inherit;
  font: inherit;
  text-align: left;
  cursor: pointer;
}
.fisher-toggle:hover {
  background: var(--color-background-mute);
}
.fisher-who {
  display: flex;
  flex-wrap: wrap;
  align-items: baseline;
  gap: 0.5rem;
}
.fisher-score {
  font-weight: 600;
  color: var(--color-heading);
}
.fisher-detail {
  padding: 0 1rem 0.75rem;
}
.fish-table {
  --bs-table-bg: transparent;
  --bs-table-color: var(--color-text);
  --bs-table-border-color: var(--color-border);
  margin: 0;
}
.fish-table th {
  color: var(--color-text-muted);
  font-weight: 600;
}
</style>
