<script setup lang="ts">
import { API_ROUTES } from '~/utils/constants'

// Public showcase for the Ridiculous Stream overlay. Signed-in streamers also
// get the download and pairing steps (OverlaySetup.vue).
const auth = useAuthStore()

// auth.client.ts resolves the session before hydration, so the client's first
// render must repeat the server's placeholder. Everything here that
// depends on auth state goes through `session`.
const mounted = ref(false)
onMounted(() => {
  mounted.value = true
})
const session = computed(() => {
  if (!mounted.value || !auth.initialized) return 'pending'
  return auth.user ? 'signed-in' : 'signed-out'
})

const features = [
  {
    title: 'Interactive viewer drops',
    body: 'Viewers rain beans and toss grenades onto your screen with channel points and chat. It all bounces around with real physics.',
  },
  {
    title: 'Live stream alerts',
    body: 'Follows, subs, gift subs, raids and cheers pop up on screen the moment they happen.',
  },
  {
    title: 'Slots, on screen',
    body: 'When someone types !slots in your chat, an animated slot machine spins their result live on stream.',
  },
  {
    title: 'Power-ups',
    body: 'Let viewers spend Bits on Power-ups like a bean avalanche or a jumpscare. They stay off until you switch them on.',
  },
  {
    title: 'On-screen effects',
    body: 'Snow, lasers, zero gravity, even a nuke: full-screen chaos on cue.',
  },
  {
    title: 'Stays out of your way',
    body: 'It’s a transparent window on top of your desktop, and your clicks pass straight through to whatever is underneath.',
  },
]

const steps = [
  'Download and launch the overlay',
  'Pair it with your channel',
  'Check that it’s connected',
]

useHead({
  title: 'Ridiculous Stream overlay — peanutbudderbot',
  meta: [
    {
      name: 'description',
      content:
        'A free Twitch stream overlay with viewer drops, live alerts, slots animations, Power-ups and on-screen effects. In early development.',
    },
  ],
})
</script>

<template>
  <div class="overlay-page">
    <section class="hero" aria-labelledby="overlay-heading">
      <div>
        <p class="eyebrow">Stream overlay · Early development</p>
        <h1 id="overlay-heading" class="hero-title">
          Let your chat make your stream <span class="green">ridiculous</span>.
        </h1>
        <p class="hero-lede">
          Ridiculous Stream is a free desktop overlay that turns follows, Bits, channel points and
          chat commands into things that actually happen on your screen.
        </p>
        <div class="hero-actions">
          <a
            v-if="session === 'signed-out'"
            class="btn btn-twitch btn-lg"
            :href="API_ROUTES.TwitchStart"
            >Sign in with Twitch</a
          >
          <a v-else-if="session === 'signed-in'" class="btn btn-primary btn-lg" href="#setup"
            >Set it up</a
          >
          <a class="btn btn-secondary btn-lg" href="#features">See what it does</a>
        </div>
      </div>

      <figure class="preview">
        <div class="preview-screen" aria-hidden="true">
          <div class="preview-alert"><strong>New follower!</strong> Thanks for the follow</div>
          <div class="preview-reels"><span>🍒</span><span>🍒</span><span>🍒</span></div>
          <div class="preview-beans">
            <span>🫘</span><span>🫘</span><span>💣</span><span>🫘</span><span>🫘</span>
          </div>
        </div>
        <figcaption>Illustration, not a screenshot.</figcaption>
      </figure>
    </section>

    <section class="disclaimer" aria-labelledby="disclaimer-heading">
      <h2 id="disclaimer-heading">Heads up: this is unfinished software</h2>
      <p>
        The overlay is in early development. Expect bugs, rough edges, missing features and changes
        that may break your setup. Some features need extra configuration inside the app, and only a
        Windows build is available here. Try it off stream before you rely on it live.
      </p>
    </section>

    <section id="features" aria-labelledby="features-heading">
      <h2 id="features-heading" class="section-title">What it does</h2>
      <ul class="feature-grid">
        <li v-for="f in features" :key="f.title" class="card-panel feature">
          <h3 class="feature-title">{{ f.title }}</h3>
          <p class="feature-body">{{ f.body }}</p>
        </li>
      </ul>
    </section>

    <section id="setup" aria-labelledby="setup-heading">
      <h2 id="setup-heading" class="section-title">Set it up in three steps</h2>

      <p v-if="session === 'pending'" class="card-panel pending" aria-live="polite">
        Checking your session…
      </p>

      <div v-else-if="session === 'signed-out'" class="card-panel locked">
        <ol class="locked-steps">
          <li v-for="step in steps" :key="step">{{ step }}</li>
        </ol>
        <p>
          Sign in to unlock the download and pairing. It’s open to every streamer. After signing in,
          choose <strong>Overlay</strong> in the menu to come back here.
        </p>
        <a class="btn btn-twitch btn-lg" :href="API_ROUTES.TwitchStart">Sign in with Twitch</a>
      </div>

      <OverlaySetup v-else />
    </section>
  </div>
</template>

<style scoped>
.overlay-page {
  display: flex;
  flex-direction: column;
  gap: 2.5rem;
}
.hero {
  display: grid;
  grid-template-columns: minmax(0, 1.4fr) minmax(0, 1fr);
  align-items: center;
  gap: 2.5rem;
  padding-top: 1.5rem;
}
.eyebrow {
  display: inline-block;
  margin-bottom: 1rem;
  padding: 0.2rem 0.7rem;
  border: 1px solid var(--nv-c-purple-a40);
  border-radius: 999px;
  background: var(--color-secondary-soft);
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
.hero-title .green {
  font-weight: inherit;
}
.hero-lede {
  max-width: 40rem;
  margin-bottom: 1.75rem;
  font-size: 1.15rem;
}
.hero-actions {
  display: flex;
  flex-wrap: wrap;
  gap: 0.75rem;
}

/* ---------- Decorative preview ---------- */
.preview {
  margin: 0;
}
.preview-screen {
  display: flex;
  flex-direction: column;
  align-items: center;
  justify-content: space-between;
  aspect-ratio: 16 / 10;
  padding: 1rem;
  overflow: hidden;
  border: 1px solid var(--color-border-hover);
  border-radius: var(--radius-lg);
  background: linear-gradient(160deg, var(--nv-c-purple-a20), var(--nv-c-green-a10));
}
.preview-alert {
  padding: 0.4rem 0.9rem;
  border: 1px solid var(--nv-c-purple-a40);
  border-radius: var(--radius-sm);
  background: var(--color-background-soft);
  font-size: 0.85rem;
}
.preview-alert strong {
  color: var(--color-link);
  font-weight: 600;
}
.preview-reels {
  display: flex;
  gap: 0.4rem;
  padding: 0.5rem;
  border: 1px solid var(--nv-c-green-a50);
  border-radius: var(--radius-md);
  background: var(--color-background-soft);
  font-size: 1.5rem;
}
.preview-reels span {
  padding: 0 0.5rem;
  border-radius: var(--radius-sm);
  background: var(--color-background-mute);
}
.preview-beans {
  display: flex;
  gap: 0.8rem;
  font-size: 1.3rem;
}
.preview-beans span:nth-child(odd) {
  transform: translateY(-0.7rem) rotate(-25deg);
}
.preview-beans span:nth-child(even) {
  transform: rotate(30deg);
}
.preview figcaption {
  margin-top: 0.5rem;
  color: var(--color-text-muted);
  font-size: 0.82rem;
  text-align: center;
}

/* ---------- Sections ---------- */
.disclaimer {
  padding: 1.25rem 1.5rem;
  border: 1px solid var(--nv-c-amber-a35);
  border-radius: var(--radius-md);
  background: var(--nv-c-amber-a08);
}
.disclaimer h2 {
  margin-bottom: 0.4rem;
  font-size: 1.15rem;
  font-weight: 600;
}
.disclaimer p {
  margin: 0;
  max-width: 80ch;
}
#features,
#setup {
  scroll-margin-top: calc(var(--shell-topbar-height) + 1rem);
}
.section-title {
  margin-bottom: 1rem;
  font-size: 1.5rem;
  font-weight: 600;
}
.feature-grid {
  list-style: none;
  margin: 0;
  padding: 0;
  display: grid;
  gap: 1rem;
  grid-template-columns: repeat(auto-fit, minmax(min(17rem, 100%), 1fr));
}
.card-panel.feature {
  margin-top: 0;
  padding: 1.25rem;
}
.feature-title {
  margin-bottom: 0.4rem;
  font-size: 1.05rem;
  font-weight: 600;
}
.feature-body {
  margin: 0;
  color: var(--color-text-muted);
}
.pending {
  margin: 0;
  color: var(--color-text-soft);
  text-align: center;
}
.locked p {
  max-width: 70ch;
  margin: 1rem 0;
}
.locked strong {
  font-weight: 600;
  color: var(--color-heading);
}
.locked-steps {
  margin: 0;
  padding-left: 1.4rem;
}
.locked-steps li {
  padding: 0.15rem 0;
}
.locked-steps li::marker {
  color: var(--color-accent);
  font-weight: 700;
}
@media (max-width: 900px) {
  .hero {
    grid-template-columns: minmax(0, 1fr);
    padding-top: 0.5rem;
  }
}
</style>
