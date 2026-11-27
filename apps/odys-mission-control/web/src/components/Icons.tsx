import type { SVGProps } from 'react'

const base = (p: SVGProps<SVGSVGElement>) => ({
  width: 18,
  height: 18,
  viewBox: '0 0 24 24',
  fill: 'none',
  stroke: 'currentColor',
  strokeWidth: 1.6,
  strokeLinecap: 'round' as const,
  strokeLinejoin: 'round' as const,
  'aria-hidden': true,
  focusable: false,
  ...p,
})

export const IconWorld = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <circle cx="6" cy="7" r="2.2" />
    <circle cx="18" cy="6" r="2.2" />
    <circle cx="12" cy="17" r="2.2" />
    <path d="M8 7.6 15.8 6.4M7.2 9 10.8 15M16.9 8 13.3 15" />
  </svg>
)
export const IconBrain = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M12 4.5v15M8.5 5.5a3 3 0 0 0-3 3 3 3 0 0 0-1 5.6A3 3 0 0 0 8 19h4M15.5 5.5a3 3 0 0 1 3 3 3 3 0 0 1 1 5.6A3 3 0 0 1 16 19h-4" />
    <path d="M8.5 5.5A2.5 2.5 0 0 1 12 4.5a2.5 2.5 0 0 1 3.5 1" />
  </svg>
)
export const IconModel = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <rect x="3.5" y="4" width="17" height="12" rx="2" />
    <path d="M7 12.5 9.5 9l2.5 2.5L15 7.5l2 2.5M8 20h8M12 16v4" />
  </svg>
)
export const IconEvaluator = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M12 3.5 19 6v5.5c0 4.3-2.9 7.6-7 9-4.1-1.4-7-4.7-7-9V6l7-2.5Z" />
    <path d="m9 12 2.2 2.2L15.5 10" />
  </svg>
)
export const IconCatalog = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <rect x="4" y="4" width="16" height="16" rx="2" />
    <path d="M4 9.5h16M4 14.5h16M9.5 4v16" />
  </svg>
)
export const IconPlay = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M8 5.5v13l10-6.5-10-6.5Z" fill="currentColor" stroke="none" />
  </svg>
)
export const IconPause = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <rect x="7" y="5.5" width="3.4" height="13" rx="1" fill="currentColor" stroke="none" />
    <rect x="13.6" y="5.5" width="3.4" height="13" rx="1" fill="currentColor" stroke="none" />
  </svg>
)
export const IconSearch = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <circle cx="11" cy="11" r="6" />
    <path d="m20 20-4.2-4.2" />
  </svg>
)
export const IconPlus = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M12 5v14M5 12h14" />
  </svg>
)
export const IconMinus = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M5 12h14" />
  </svg>
)
export const IconFit = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M4 9V4h5M20 9V4h-5M4 15v5h5M20 15v5h-5" />
  </svg>
)
export const IconClose = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="m6 6 12 12M18 6 6 18" />
  </svg>
)
export const IconContract = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <path d="M7 3.5h7l4 4V20a.5.5 0 0 1-.5.5h-10.5A.5.5 0 0 1 6.5 20V4a.5.5 0 0 1 .5-.5Z" />
    <path d="M14 3.5V8h4M9.5 12h5M9.5 15.5h5" />
  </svg>
)
export const IconLock = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <rect x="5" y="10.5" width="14" height="10" rx="2" />
    <path d="M8.5 10.5V8a3.5 3.5 0 0 1 7 0v2.5" />
  </svg>
)
export const IconSeal = (p: SVGProps<SVGSVGElement>) => (
  <svg {...base(p)}>
    <circle cx="12" cy="10" r="6" />
    <path d="m9.5 10 1.8 1.8 3.2-3.4M9 15.5 8 21l4-2 4 2-1-5.5" />
  </svg>
)
export const IconStatus = ({ status, ...p }: SVGProps<SVGSVGElement> & { status: 'ok' | 'degraded' | 'critical' | 'unknown' }) => {
  if (status === 'ok')
    return (
      <svg {...base(p)}>
        <circle cx="12" cy="12" r="7" />
        <path d="m9 12 2 2 4-4.2" />
      </svg>
    )
  if (status === 'degraded')
    return (
      <svg {...base(p)}>
        <path d="M12 4.5 20 19H4l8-14.5Z" />
        <path d="M12 10v4M12 16.6v.2" />
      </svg>
    )
  if (status === 'critical')
    return (
      <svg {...base(p)}>
        <path d="M8.5 3.5h7l5 5v7l-5 5h-7l-5-5v-7l5-5Z" />
        <path d="m9.5 9.5 5 5M14.5 9.5l-5 5" />
      </svg>
    )
  return (
    <svg {...base(p)}>
      <circle cx="12" cy="12" r="7" strokeDasharray="2.5 2.5" />
    </svg>
  )
}

export function OdysMark({ size = 26 }: { size?: number }) {
  return (
    <svg width={size} height={size} viewBox="0 0 32 32" aria-hidden focusable={false} className="odys-mark">
      <circle cx="16" cy="16" r="9" fill="none" stroke="var(--world)" strokeWidth="2.1" />
      <path d="M4.5 19.8c4.8-6.4 18.2-6.4 23 0" fill="none" stroke="var(--evaluator)" strokeWidth="1.6" strokeLinecap="round" />
      <circle cx="16" cy="16" r="2.5" fill="var(--brain)" />
    </svg>
  )
}
