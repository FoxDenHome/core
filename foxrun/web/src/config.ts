// The game's tuning: physics, stages (the flags are in themes.ts). World units: the view is ~720
// units tall. Times are in seconds.

// Running.
export const G = 2600; // gravity in the air
export const G_SLOPE = 1700; // gravity along the track: downhill speeds up, uphill slows
export const JUMP_V = 950;
export const DJUMP_V = 850;
export const JUMP_CUT = 420;
export const ACCEL = 900; // auto-run acceleration up to cruise speed
export const DRAG = 0.35; // how fast extra speed bleeds back to cruise
export const MAX_V = 2600;
export const LOOP_MIN = 900;
export const COYOTE = 0.1;
export const BUFFER = 0.13;
export const DASH_T = 0.28;
export const DASH_BOOST = 520;
export const DASH_CD = 0.55; // between dashes

// Wings: flap to climb, through gaps in firewall pylons, at a fixed speed.
export const WING_G = 1700;
export const FLAP_V = 640;
export const WING_FALL = 900;
export const PYLON_W = 56;

// Ball: momentum only. No running, just rolling, and jumping.
export const BALL_G = 2300; // gravity along the track
export const BALL_FRIC = 40;
export const BALL_LOSS = BALL_FRIC / BALL_G; // height of momentum lost per unit rolled
export const BALL_SAFE = 70; // the least height of momentum the track leaves the ball
export const BALL_STALL = 60;
export const BALL_R = 21;

// Catching up, online: a runner this far behind the leader starts to run at
// the leader's pace and then some, up to CATCHUP_SURGE faster at CATCHUP_FULL
// behind. Faster is not easier: the track does not slow down for them.
export const CATCHUP_FROM = 3000;
export const CATCHUP_FULL = 18000;
export const CATCHUP_SURGE = 0.3;
/** Online, a new run starts at most this far behind the leader (with a score of 0). */
export const SPAWN_BEHIND = 2.5 * CATCHUP_FULL;

export const STEP = 1 / 120; // simulation step
export const DS = 6; // track sample spacing
export const HB_W = 40; // the fox's hitbox
export const HB_H = 40;
export const THEME_EVERY = 40; // crystals per theme change
/** World units per metre on the HUD. */
export const METRE = 60;
// Distance at which each music level (1..5) kicks in.
export const STAGES = [0, 7000, 22000, 45000, 80000];
export const FONT = 'ui-monospace, Menlo, Consolas, "DejaVu Sans Mono", monospace';

/** The stage (1..5) `run` units into a run. */
export const stageAt = (run: number): number => {
  let stage = 1;
  while (stage < STAGES.length && run >= STAGES[stage]) stage++;
  return stage;
};

/** Cruise speed `run` units into a run: it rises as the run goes on. */
export const cruiseAt = (run: number): number => 650 + 850 * (1 - Math.exp(-Math.max(0, run) / 150000));
export const bpmFor = (cruise: number): number => Math.round(128 + ((cruise - 650) / 850) * 50);
