import { useEffect, useId, useState } from 'react';
import type { ReactNode } from 'react';
import type { CoverScene, CoverSpec } from '../lib/catalog.ts';
import { hashString } from '../lib/format.ts';

function rand(seed: string, index: number): number {
  return (hashString(`${seed}#${index}`) % 10000) / 10000;
}

function stars(seed: string, count: number, maxY = 220): ReactNode[] {
  const nodes: ReactNode[] = [];
  for (let index = 0; index < count; index += 1) {
    const x = rand(seed, index * 5) * 640;
    const y = rand(seed, index * 5 + 1) * maxY;
    const r = 0.5 + rand(seed, index * 5 + 2) * 1.5;
    const opacity = 0.35 + rand(seed, index * 5 + 3) * 0.65;
    nodes.push(
      <circle key={`star-${index}`} cx={x.toFixed(1)} cy={y.toFixed(1)} r={r.toFixed(2)} fill="#F8FAFC" opacity={opacity.toFixed(2)} />,
    );
  }
  return nodes;
}

function windows(seed: string, x: number, y: number, w: number, h: number, accent: string, secondary: string, index: number): ReactNode[] {
  const cols = Math.max(2, Math.floor(w / 16));
  const rows = Math.max(2, Math.floor(h / 18));
  const nodes: ReactNode[] = [];
  for (let row = 0; row < rows; row += 1) {
    for (let col = 0; col < cols; col += 1) {
      const n = index * 31 + row * 7 + col;
      if (rand(seed, n) < 0.48) {
        continue;
      }
      const color = rand(seed, n + 3) > 0.72 ? secondary : rand(seed, n + 9) > 0.6 ? '#F59E0B' : accent;
      nodes.push(
        <rect
          key={`w-${index}-${row}-${col}`}
          x={(x + 6 + col * (w / cols)).toFixed(1)}
          y={(y + 7 + row * (h / rows)).toFixed(1)}
          width={Math.max(2, w / cols - 5).toFixed(1)}
          height={Math.max(2, h / rows - 7).toFixed(1)}
          fill={color}
          opacity={(0.18 + rand(seed, n + 5) * 0.55).toFixed(2)}
        />,
      );
    }
  }
  return nodes;
}

interface SceneProps {
  scene: CoverScene;
  hue: number;
  accent: string;
  secondary: string;
  seed: string;
  ids: { sky: string; glow: string; planet: string; panel: string; beam: string };
}

function renderScene({ scene, hue, accent, secondary, seed, ids }: SceneProps): ReactNode {
  const sky = `hsl(${hue} 52% 10%)`;
  const mid = `hsl(${hue} 46% 5%)`;

  if (scene === 'space' || scene === 'planet' || scene === 'nebula' || scene === 'ocean') {
    const planetCx = scene === 'nebula' ? 450 : 420;
    const planetCy = scene === 'nebula' ? 120 : 150;
    const planetR = scene === 'planet' ? 122 : scene === 'ocean' ? 78 : 96;
    return (
      <g>
        <rect width="640" height="360" fill={`url(#${ids.sky})`} />
        <ellipse cx="300" cy="110" rx="310" ry="170" fill={secondary} opacity="0.2" />
        <ellipse cx="500" cy="220" rx="240" ry="140" fill={accent} opacity="0.16" />
        <ellipse cx="140" cy="250" rx="180" ry="120" fill={secondary} opacity="0.12" />
        {stars(seed, 110, scene === 'ocean' ? 170 : 350)}
        {scene === 'nebula' ? (
          <>
            <ellipse cx="260" cy="170" rx="190" ry="70" fill={secondary} opacity="0.22" transform="rotate(-18 260 170)" />
            <ellipse cx="360" cy="150" rx="130" ry="48" fill={accent} opacity="0.22" transform="rotate(-24 360 150)" />
            <ellipse cx="320" cy="190" rx="90" ry="34" fill="#F8FAFC" opacity="0.08" transform="rotate(-10 320 190)" />
          </>
        ) : null}
        {scene === 'ocean' ? (
          <>
            <rect y="215" width="640" height="145" fill="#04121F" />
            {[0, 1, 2, 3, 4, 5].map((row) => (
              <path
                key={`wave-${row}`}
                d={`M0 ${232 + row * 20} Q 80 ${222 + row * 20} 160 ${232 + row * 20} T 320 ${232 + row * 20} T 480 ${232 + row * 20} T 640 ${232 + row * 20}`}
                fill="none"
                stroke={row % 2 === 0 ? secondary : accent}
                strokeOpacity={0.28 + row * 0.06}
                strokeWidth="2"
              />
            ))}
          </>
        ) : (
          <>
            <circle cx={planetCx} cy={planetCy} r={planetR} fill={`url(#${ids.planet})`} />
            <circle cx={planetCx} cy={planetCy} r={planetR + 5} fill="none" stroke={secondary} strokeOpacity="0.4" strokeWidth="2" />
            {scene !== 'nebula' ? (
              <ellipse
                cx={planetCx}
                cy={planetCy}
                rx={planetR * 1.72}
                ry={planetR * 0.36}
                fill="none"
                stroke={accent}
                strokeOpacity="0.55"
                strokeWidth="5"
                transform={`rotate(-18 ${planetCx} ${planetCy})`}
              />
            ) : null}
            <path
              d={`M ${planetCx - planetR * 0.7} ${planetCy - planetR * 0.2} Q ${planetCx} ${planetCy + planetR * 0.28} ${planetCx + planetR * 0.8} ${planetCy - planetR * 0.35}`}
              fill="none"
              stroke="#F8FAFC"
              strokeOpacity="0.14"
              strokeWidth="2"
            />
          </>
        )}
        {scene === 'space' ? (
          <g opacity="0.85">
            <circle cx="126" cy="262" r="16" fill="#0B1020" stroke={secondary} strokeOpacity="0.7" strokeWidth="2" />
            <rect x="114" y="278" width="24" height="40" rx="8" fill="#0B1020" stroke={secondary} strokeOpacity="0.5" strokeWidth="2" />
            <rect x="110" y="288" width="10" height="26" rx="5" fill="#0B1020" stroke={secondary} strokeOpacity="0.4" />
            <rect x="132" y="288" width="10" height="26" rx="5" fill="#0B1020" stroke={secondary} strokeOpacity="0.4" />
          </g>
        ) : null}
        {/* Cockpit / cinematic vignette frame */}
        <path d="M0 0 H640 V46 Q320 92 0 46 Z" fill="#020306" opacity="0.72" />
        <path d="M0 360 H640 V318 Q320 280 0 318 Z" fill="#020306" opacity="0.8" />
      </g>
    );
  }

  if (scene === 'city' || scene === 'racing') {
    return (
      <g>
        <rect width="640" height="360" fill={`url(#${ids.sky})`} />
        <circle cx="520" cy="72" r="36" fill="#F8FAFC" opacity="0.12" />
        <ellipse cx="330" cy="230" rx="300" ry="150" fill={`url(#${ids.glow})`} />
        {Array.from({ length: 11 }, (_, index) => {
          const width = 42 + rand(seed, index) * 46;
          const height = 90 + rand(seed, index + 20) * 150;
          const x = index * 62 - 16;
          const y = 360 - height;
          const buildingHue = hue + (index % 3) * 12;
          return (
            <g key={`bld-${index}`}>
              <rect x={x} y={y} width={width} height={height} fill={`hsl(${buildingHue} 35% ${7 + (index % 4) * 2}%)`} />
              {windows(seed, x, y, width, height, accent, secondary, index)}
              {index % 3 === 0 ? (
                <>
                  <rect x={x + width / 2 - 4} y={y + 10} width="8" height={height * 0.36} fill={accent} opacity="0.7" rx="2" />
                  <rect x={x + width / 2 - 1.5} y={y + 10} width="3" height={height * 0.36} fill="#FFF" opacity="0.65" />
                </>
              ) : null}
            </g>
          );
        })}
        {scene === 'racing' ? (
          <>
            <path d="M180 360 L300 230 H340 L460 360 Z" fill="#09090B" />
            <path d="M300 230 L316 230 L260 360 H236 Z" fill={accent} opacity="0.65" />
            <path d="M340 230 L324 230 L380 360 H404 Z" fill={secondary} opacity="0.65" />
            <rect x="250" y="262" width="140" height="42" rx="14" fill="#111118" stroke={accent} strokeOpacity="0.55" />
            <circle cx="282" cy="304" r="14" fill="#050507" stroke={secondary} strokeWidth="3" />
            <circle cx="362" cy="304" r="14" fill="#050507" stroke={secondary} strokeWidth="3" />
            <rect x="272" y="270" width="34" height="7" rx="3" fill={accent} opacity="0.9" />
            <rect x="336" y="270" width="34" height="7" rx="3" fill="#F8FAFC" opacity="0.8" />
          </>
        ) : (
          <>
            <rect y="300" width="640" height="60" fill="#050608" />
            <rect y="305" width="640" height="2" fill={accent} opacity="0.25" />
            <rect y="322" width="640" height="2" fill={secondary} opacity="0.22" />
            <ellipse cx="320" cy="342" rx="210" ry="22" fill={accent} opacity="0.16" />
            <ellipse cx="380" cy="336" rx="150" ry="16" fill={secondary} opacity="0.16" />
          </>
        )}
        <rect width="640" height="360" fill="url(#vignette)" opacity="0" />
      </g>
    );
  }

  if (scene === 'music' || scene === 'radio' || scene === 'console') {
    return (
      <g>
        <rect width="640" height="360" fill={`url(#${ids.sky})`} />
        <ellipse cx="320" cy="160" rx="300" ry="190" fill={`url(#${ids.glow})`} />
        {scene === 'radio' ? (
          <>
            <rect x="330" y="42" width="250" height="170" rx="10" fill="#0B1020" stroke={secondary} strokeOpacity="0.4" />
            <rect x="330" y="42" width="250" height="170" rx="10" fill={`url(#${ids.glow})`} opacity="0.6" />
            <circle cx="520" cy="86" r="22" fill="#F8FAFC" opacity="0.28" />
            {Array.from({ length: 9 }, (_, index) => (
              <rect
                key={`rw-${index}`}
                x={346 + index * 25}
                y={140 - rand(seed, index) * 42}
                width="14"
                height={50 + rand(seed, index + 4) * 40}
                fill={index % 2 === 0 ? accent : secondary}
                opacity="0.45"
              />
            ))}
          </>
        ) : null}
        {scene === 'console' ? (
          <>
            <rect x="340" y="64" width="220" height="130" rx="8" fill="#0A0F1C" stroke={secondary} strokeOpacity="0.5" />
            {[0, 1, 2, 3, 4, 5].map((index) => (
              <rect
                key={`bar-${index}`}
                x={362 + index * 30}
                y={150 - (30 + rand(seed, index) * 70)}
                width="16"
                height={30 + rand(seed, index) * 70}
                rx="3"
                fill={index % 2 === 0 ? secondary : accent}
                opacity="0.75"
              />
            ))}
            <rect x="120" y="228" width="400" height="64" rx="12" fill="#101018" stroke={secondary} strokeOpacity="0.4" />
            <circle cx="200" cy="260" r="26" fill="#0A0A10" stroke={secondary} strokeWidth="3" />
            <circle cx="438" cy="260" r="26" fill="#0A0A10" stroke={accent} strokeWidth="3" />
            <rect x="270" y="244" width="100" height="32" rx="16" fill="#1B1B25" />
          </>
        ) : null}
        {scene === 'music' ? (
          <>
            <circle cx="320" cy="122" r="76" fill={accent} opacity="0.25" />
            <circle cx="320" cy="122" r="118" fill="none" stroke={accent} strokeOpacity="0.24" strokeWidth="2" />
            <circle cx="320" cy="122" r="164" fill="none" stroke={secondary} strokeOpacity="0.18" strokeWidth="2" />
            <path d="M320 156 V286" stroke="#F8FAFC" strokeOpacity="0.75" strokeWidth="4" />
            <rect x="300" y="128" width="40" height="64" rx="20" fill="#12121A" stroke={secondary} strokeWidth="3" />
            <path d="M320 286 L268 318 M320 286 L372 318" stroke="#F8FAFC" strokeOpacity="0.5" strokeWidth="4" />
            <path d="M560 118 v108 l44 -18 v-72 l-44 18 z" fill="#0C0C12" stroke={secondary} strokeOpacity="0.5" />
            <circle cx="552" cy="230" r="13" fill="#0C0C12" stroke={secondary} strokeOpacity="0.5" />
          </>
        ) : null}
        {scene === 'radio' ? (
          <>
            <rect x="150" y="242" width="330" height="72" rx="10" fill="#12111B" stroke={secondary} strokeOpacity="0.35" />
            <rect x="190" y="186" width="18" height="66" rx="9" fill="#0B0B12" stroke={secondary} strokeOpacity="0.6" />
            <circle cx="199" cy="182" r="16" fill="#0B0B12" stroke={secondary} strokeOpacity="0.6" />
            <circle cx="430" cy="132" r="48" fill="#F59E0B" opacity="0.16" />
          </>
        ) : null}
        {Array.from({ length: 12 }, (_, index) => (
          <circle
            key={`bokeh-${index}`}
            cx={40 + rand(seed, index + 40) * 560}
            cy={40 + rand(seed, index + 60) * 270}
            r={4 + rand(seed, index + 80) * 12}
            fill={index % 2 === 0 ? accent : secondary}
            opacity={0.1 + rand(seed, index + 90) * 0.18}
          />
        ))}
      </g>
    );
  }

  // stage / concert / tech fallback
  const isTech = scene === 'tech';
  return (
    <g>
      <rect width="640" height="360" fill={`url(#${ids.sky})`} />
      <ellipse cx="320" cy="150" rx="330" ry="190" fill={`url(#${ids.glow})`} />
      <rect x="0" y="38" width="640" height="10" fill="#0B0B10" opacity="0.8" />
      <rect x="0" y="70" width="640" height="4" fill={secondary} opacity="0.25" />
      {Array.from({ length: 7 }, (_, index) => {
        const x = 50 + index * 92;
        const beamColor = index % 3 === 0 ? '#F8FAFC' : index % 2 === 0 ? accent : secondary;
        return (
          <polygon
            key={`beam-${index}`}
            points={`${x},34 ${x + 22},34 ${x + 110 + (index % 3) * 24},320 ${x - 80 - (index % 2) * 20},320`}
            fill={beamColor}
            opacity={0.1 + (index % 3) * 0.05}
          />
        );
      })}
      {isTech ? (
        <>
          <rect x="176" y="106" width="288" height="142" rx="10" fill="#071120" stroke={secondary} strokeOpacity="0.55" />
          <circle cx="320" cy="176" r="44" fill="none" stroke={secondary} strokeWidth="3" opacity="0.7" />
          <circle cx="320" cy="176" r="22" fill={secondary} opacity="0.55" />
          <rect x="200" y="126" width="62" height="8" rx="4" fill={accent} opacity="0.85" />
          <rect x="200" y="218" width="120" height="6" rx="3" fill="#F8FAFC" opacity="0.35" />
        </>
      ) : (
        <>
          <rect x="196" y="98" width="248" height="128" rx="8" fill="#090912" stroke={accent} strokeOpacity="0.35" />
          <rect x="214" y="116" width="212" height="92" rx="4" fill={accent} opacity="0.2" />
          {[0, 1, 2, 3].map((index) => (
            <rect
              key={`screenbar-${index}`}
              x={232 + index * 46}
              y={178 - (18 + rand(seed, index + 120) * 46)}
              width="28"
              height={18 + rand(seed, index + 120) * 46}
              rx="3"
              fill={index % 2 === 0 ? accent : secondary}
              opacity="0.75"
            />
          ))}
        </>
      )}
      {/* Stage floor */}
      <rect y="286" width="640" height="74" fill="#050507" />
      <rect y="286" width="640" height="2" fill={accent} opacity="0.35" />
      {/* Crowd silhouettes */}
      {Array.from({ length: 26 }, (_, index) => {
        const x = 8 + index * 25 + rand(seed, index + 200) * 10;
        const r = 8 + rand(seed, index + 220) * 4;
        return (
          <g key={`crowd-${index}`} opacity="0.92">
            <circle cx={x} cy={318 - rand(seed, index + 240) * 12} r={r} fill="#030304" />
            <rect x={x - r - 2} y={326} width={r * 2 + 4} height={34} rx={r} fill="#030304" />
            {index % 3 === 0 ? (
              <rect x={x} y={300} width="3" height="18" rx="1.5" fill={index % 2 === 0 ? accent : secondary} opacity="0.9" />
            ) : null}
          </g>
        );
      })}
      <rect y="338" width="640" height="22" fill="#020203" opacity="0.85" />
    </g>
  );
}

export interface MediaCoverProps {
  cover: CoverSpec;
  className?: string;
  label?: string;
  /** Optional real cover image (e.g. MinIO `/minio-vod/vod-media/.../cover.jpg`). */
  imageUrl?: string;
  children?: ReactNode;
}

export function MediaCover({ cover, className = '', label, imageUrl, children }: MediaCoverProps) {
  const rawId = useId().replace(/[^a-zA-Z0-9_-]/g, '');
  const [imageFailed, setImageFailed] = useState(false);
  useEffect(() => {
    setImageFailed(false);
  }, [imageUrl]);
  const resolvedImageUrl = typeof imageUrl === 'string' ? imageUrl.trim() : '';
  const showImage = resolvedImageUrl !== '' && !imageFailed;
  const ids = {
    sky: `sky-${rawId}`,
    glow: `glow-${rawId}`,
    planet: `planet-${rawId}`,
    panel: `panel-${rawId}`,
    beam: `beam-${rawId}`,
  };
  const hue = Number.isFinite(cover.hue) ? ((cover.hue % 360) + 360) % 360 : 320;
  return (
    <div className={`media-cover ${className}`.trim()}>
      {showImage ? (
        <img
          className="media-cover-image"
          src={resolvedImageUrl}
          alt={label ?? ''}
          loading="lazy"
          onError={() => setImageFailed(true)}
        />
      ) : null}
      <svg
        viewBox="0 0 640 360"
        preserveAspectRatio="xMidYMid slice"
        className="media-cover-svg"
        role={label ? 'img' : undefined}
        aria-label={label}
        aria-hidden={label ? undefined : true}
      >
        <defs>
          <linearGradient id={ids.sky} x1="0" y1="0" x2="0" y2="1">
            <stop offset="0%" stopColor={`hsl(${hue} 48% 12%)`} />
            <stop offset="52%" stopColor={`hsl(${hue} 42% 6%)`} />
            <stop offset="100%" stopColor="#030305" />
          </linearGradient>
          <radialGradient id={ids.glow} cx="50%" cy="48%" r="58%">
            <stop offset="0%" stopColor={cover.accent} stopOpacity="0.68" />
            <stop offset="45%" stopColor={cover.secondary} stopOpacity="0.26" />
            <stop offset="100%" stopColor="#000000" stopOpacity="0" />
          </radialGradient>
          <radialGradient id={ids.planet} cx="34%" cy="28%" r="78%">
            <stop offset="0%" stopColor={`hsl(${hue} 80% 72%)`} />
            <stop offset="52%" stopColor={`hsl(${hue + 12} 58% 32%)`} />
            <stop offset="100%" stopColor="#05070F" />
          </radialGradient>
          <linearGradient id={ids.panel} x1="0" y1="0" x2="1" y2="1">
            <stop offset="0%" stopColor={cover.accent} stopOpacity="0.32" />
            <stop offset="100%" stopColor={cover.secondary} stopOpacity="0.12" />
          </linearGradient>
        </defs>
        <rect width="640" height="360" fill={`hsl(${hue} 52% 10%)`} />
        {renderScene({
          scene: cover.scene,
          hue,
          accent: cover.accent,
          secondary: cover.secondary,
          seed: cover.seed,
          ids,
        })}
        <rect width="640" height="360" fill="url(#cover-bottom-fade)" opacity="0" />
      </svg>
      {children}
    </div>
  );
}
