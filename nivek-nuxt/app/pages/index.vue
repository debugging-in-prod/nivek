<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'
import { DASH_PANELS } from '~/utils/navigation'

const auth = useAuthStore()
const { activePanel, selectPanel } = useDashPanels()

// auth.client.ts resolves the session before hydration, so the client's first
// render must repeat the server's placeholder. Swapping after mount makes Vue
// replace the root instead of reusing the server's div with its stale class.
const mounted = ref(false)
onMounted(() => {
  mounted.value = true
})

const displayName = computed(
  () =>
    auth.user?.twitch_display_name || auth.user?.twitch_login || auth.user?.username || 'Streamer',
)

function getGreeting(date: Date = new Date()): string {
  const hour = date.getHours()
  if (hour >= 12 && hour < 18) return 'Good Afternoon'
  if (hour >= 18 || hour < 5) return 'Good Evening'
  return 'Good Morning'
}

const features = [
  {
    title: 'Shoutouts on autopilot',
    body: 'AutoShout greets your regulars and fellow streamers the first time they chat each stream.',
  },
  {
    title: 'Chat mini-games',
    body: 'Fishing, slots, roulette and a channel currency your viewers actually compete over.',
  },
  {
    title: 'Messages that respect your chat',
    body: 'Recurring messages only post while you’re live and chat is active, never into an empty room.',
  },
  {
    title: 'Your commands, your rules',
    body: 'Add custom commands and tune who can use built-ins, and how often, from one dashboard.',
  },
]
</script>

<template>
  <div v-if="!mounted || !auth.initialized" class="auth-loading" aria-live="polite">
    Checking your session…
  </div>

  <div v-else-if="!auth.user" class="home">
    <section class="hero" aria-labelledby="hero-heading">
      <p class="eyebrow">Twitch chat bot</p>
      <h1 id="hero-heading" class="hero-title">
        A friendly bot that keeps your Twitch chat <span class="green">fun</span>, not noisy.
      </h1>
      <p class="hero-lede">
        <a href="https://twitch.tv/peanutbudderbot/">peanutbudderbot</a> runs shoutouts, mini-games,
        recurring messages and custom commands for your channel. Sign in to add it to your chat and
        set it up in a couple of minutes.
      </p>
      <div class="hero-actions">
        <a class="btn btn-twitch btn-lg" :href="API_ROUTES.TwitchStart">Sign in with Twitch</a>
        <NuxtLink class="btn btn-secondary btn-lg" to="/commands">Browse commands</NuxtLink>
      </div>
      <p class="hero-note">
        Prefer chat? Type <code>!joinme</code> in
        <a href="https://twitch.tv/timallenfanclubofficial/">my chat</a> or
        <a href="https://twitch.tv/peanutbudderbot/">the bot’s chat</a>. The broadcaster or a
        moderator can remove it any time with <code>!banish</code>.
      </p>
    </section>

    <section class="features" aria-labelledby="features-heading">
      <h2 id="features-heading" class="sr-only">What the bot does</h2>
      <ul class="feature-grid">
        <li v-for="f in features" :key="f.title" class="card-panel feature">
          <h3 class="feature-title">{{ f.title }}</h3>
          <p class="feature-body">{{ f.body }}</p>
        </li>
      </ul>
    </section>

    <BotStats />

    <section class="card-panel about" aria-labelledby="about-heading">
      <h2 id="about-heading" class="about-title">Built in the open</h2>
      <p>
        This is a hobby project that’s been a lot of fun to build. Read the
        <NuxtLink to="/devlog">devlog</NuxtLink> for the thinking (and the struggles) behind it. The
        whole project is <a href="https://github.com/debugging-in-prod/nivek/">open source</a>, so
        feel free to contribute or fork it.
      </p>
    </section>
  </div>

  <div v-else class="dashboard">
    <section class="card-panel dash-head">
      <div>
        <h1 class="dash-greeting">
          {{ getGreeting() }}, <span class="green">{{ displayName }}</span>
        </h1>
        <PersonalGreeting v-if="auth.user.greeting_enabled" />
        <p class="meta">Manage how peanutbudderbot behaves in your chat.</p>
      </div>
      <BotOptInToggle />
    </section>

    <section v-show="activePanel === null" aria-labelledby="overview-heading">
      <h2 id="overview-heading" class="section-label">Bot settings</h2>
      <ul class="panel-grid">
        <li v-for="p in DASH_PANELS" :key="p.id">
          <button type="button" class="panel-card" @click="selectPanel(p.id)">
            <span class="panel-card-title">{{ p.label }}</span>
            <span class="panel-card-summary">{{ p.summary }}</span>
          </button>
        </li>
      </ul>
    </section>

    <section v-show="activePanel !== null" class="card-panel panel-host">
      <button type="button" class="btn btn-secondary btn-sm back" @click="selectPanel(null)">
        <span aria-hidden="true">←</span> All settings
      </button>
      <div :class="{ hidden: activePanel !== 'autoshout' }"><AutoShout /></div>
      <div :class="{ hidden: activePanel !== 'fishing' }"><FishScore /></div>
      <div :class="{ hidden: activePanel !== 'dad' }"><DadResponses /></div>
      <div :class="{ hidden: activePanel !== 'promo' }"><Promos /></div>
      <div :class="{ hidden: activePanel !== 'stalk' }"><Stalk /></div>
      <div :class="{ hidden: activePanel !== 'goal' }"><BitsGoal /></div>
      <div :class="{ hidden: activePanel !== 'currency' }"><CurrencySettings /></div>
      <div :class="{ hidden: activePanel !== 'customcmd' }"><CustomCommands /></div>
      <div :class="{ hidden: activePanel !== 'cmdsettings' }"><CommandSettings /></div>
    </section>
  </div>
</template>

<style scoped>
.auth-loading {
  min-height: 8rem;
  display: grid;
  place-items: center;
  color: var(--color-text-soft);
}

/* ---------- Public homepage ---------- */
.home {
  display: flex;
  flex-direction: column;
  gap: 2.5rem;
}
.hero {
  padding: 2.5rem 0 0.5rem;
  max-width: 46rem;
}
.eyebrow {
  display: inline-block;
  margin-bottom: 1rem;
  padding: 0.2rem 0.7rem;
  border-radius: 999px;
  background: var(--color-secondary-soft);
  border: 1px solid var(--nv-c-purple-a40);
  color: var(--color-link);
  font-size: 0.8rem;
  font-weight: 600;
  letter-spacing: 0.06em;
  text-transform: uppercase;
}
.hero-title {
  font-size: clamp(2rem, 4.5vw, 3.1rem);
  font-weight: 700;
  line-height: 1.15;
  letter-spacing: -0.02em;
  margin-bottom: 1rem;
}
.hero-lede {
  font-size: 1.15rem;
  color: var(--color-text);
  max-width: 40rem;
  margin-bottom: 1.75rem;
}
.hero-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
  margin-bottom: 1.25rem;
}
.hero-note {
  color: var(--color-text-muted);
  font-size: 0.92rem;
  max-width: 40rem;
}
.feature-grid {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: 1rem;
  grid-template-columns: repeat(auto-fit, minmax(15rem, 1fr));
}
.feature {
  padding: 1.25rem;
}
.card-panel.feature + .card-panel.feature {
  margin-top: 0;
}
.feature-title {
  font-size: 1.05rem;
  font-weight: 600;
  margin-bottom: 0.4rem;
}
.feature-body {
  color: var(--color-text-muted);
  margin: 0;
}
.about-title {
  font-size: 1.25rem;
  font-weight: 600;
  margin-bottom: 0.5rem;
}
.about p {
  margin: 0;
  max-width: 70ch;
}

/* ---------- Dashboard ---------- */
.dashboard {
  display: flex;
  flex-direction: column;
  gap: 1.5rem;
}
.dash-head {
  display: flex;
  flex-wrap: wrap;
  align-items: center;
  justify-content: space-between;
  gap: 1rem 2rem;
}
.dash-greeting {
  font-size: 1.75rem;
  font-weight: 700;
  margin-bottom: 0.25rem;
}
.dash-head .meta {
  margin: 0;
  font-size: 0.95rem;
}
.dashboard .section-label {
  margin-top: 0;
}
.panel-grid {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: 0.75rem;
  grid-template-columns: repeat(auto-fill, minmax(15rem, 1fr));
}
.panel-card {
  display: flex;
  flex-direction: column;
  gap: 0.3rem;
  width: 100%;
  height: 100%;
  text-align: left;
  padding: 1rem 1.1rem;
  border: 1px solid var(--color-border);
  border-radius: var(--radius-md);
  background: var(--color-background-soft);
  color: var(--color-text);
  font: inherit;
  cursor: pointer;
  transition:
    border-color 0.15s,
    background-color 0.15s;
}
.panel-card:hover {
  border-color: var(--nv-c-green-a50);
  background: var(--color-background-mute);
}
.panel-card-title {
  font-weight: 600;
  color: var(--color-heading);
}
.panel-card-summary {
  font-size: 0.9rem;
  color: var(--color-text-muted);
}
.panel-host .back {
  margin-bottom: 1.25rem;
}
.hidden {
  display: none !important;
}
</style>
