export interface ChartPoint {
  date: string;
  label: string;
  value: number;
}

export interface AreaChartProps {
  title: string;
  subtitle?: string;
  summaryValue: string;
  series: ChartPoint[];
  strokeColor?: string;
  valueFormatter?: (value: number) => string;
}

export function AreaChart({
  title,
  subtitle,
  summaryValue,
  series,
  strokeColor = "#38BDF8",
  valueFormatter = (v) => String(v),
}: AreaChartProps) {
  const width = 440;
  const height = 132;
  const padLeft = 8;
  const padRight = 8;
  const padTop = 12;
  const padBottom = 18;
  const plotW = width - padLeft - padRight;
  const plotH = height - padTop - padBottom;

  const safeSeries =
    series.length > 0
      ? series
      : [{ date: "", label: "No data", value: 0 }];

  const actualMax = Math.max(
    0,
    ...safeSeries.map((pt) => (Number.isFinite(pt.value) ? pt.value : 0))
  );
  const scaleMax = actualMax > 0 ? actualMax : 1;

  const coords = safeSeries.map((pt, idx) => {
    const x =
      safeSeries.length === 1
        ? padLeft + plotW / 2
        : padLeft + (idx / (safeSeries.length - 1)) * plotW;
    const val = Number.isFinite(pt.value) ? pt.value : 0;
    const ratio = Math.max(0, Math.min(1, val / scaleMax));
    const y = padTop + (1 - ratio) * plotH;
    return { x, y, pt };
  });

  const linePath = coords
    .map((c, idx) => `${idx === 0 ? "M" : "L"}${c.x.toFixed(1)},${c.y.toFixed(1)}`)
    .join(" ");

  const baselineY = padTop + plotH;
  const areaPath =
    coords.length > 0
      ? `${linePath} L${coords[coords.length - 1].x.toFixed(1)},${baselineY.toFixed(1)} L${coords[0].x.toFixed(1)},${baselineY.toFixed(1)} Z`
      : "";

  const firstLabel = safeSeries[0]?.label ?? "";
  const midLabel = safeSeries[Math.floor(safeSeries.length / 2)]?.label ?? "";
  const lastLabel = safeSeries[safeSeries.length - 1]?.label ?? "";

  return (
    <div className="rounded-xl border border-[#26262A] bg-[#131316] p-4">
      <div className="flex items-start justify-between gap-3">
        <div>
          <h4 className="text-sm font-semibold text-[#EDEDED]">{title}</h4>
          {subtitle && (
            <p className="mt-0.5 text-xs text-[#71717A]">{subtitle}</p>
          )}
        </div>
        <div className="text-right">
          <div className="font-mono text-lg font-semibold tabular-nums text-[#EDEDED]">
            {summaryValue}
          </div>
          <div className="font-mono text-[11px] tabular-nums text-[#71717A]">
            peak {valueFormatter(actualMax)}
          </div>
        </div>
      </div>

      <div className="mt-3">
        <svg
          viewBox={`0 0 ${width} ${height}`}
          role="img"
          aria-label={`${title} 30-day area chart`}
          className="h-32 w-full overflow-visible"
        >
          {/* Subtle gridlines */}
          {[0.25, 0.5, 0.75, 1].map((step) => {
            const y = padTop + (1 - step) * plotH;
            return (
              <line
                key={step}
                x1={padLeft}
                x2={width - padRight}
                y1={y}
                y2={y}
                stroke="#26262A"
                strokeDasharray="2 3"
                strokeWidth="1"
              />
            );
          })}
          <line
            x1={padLeft}
            x2={width - padRight}
            y1={baselineY}
            y2={baselineY}
            stroke="#26262A"
            strokeWidth="1"
          />

          {areaPath && (
            <path d={areaPath} fill={strokeColor} fillOpacity="0.12" />
          )}
          {linePath && (
            <path
              d={linePath}
              fill="none"
              stroke={strokeColor}
              strokeWidth="1.75"
              strokeLinejoin="round"
              strokeLinecap="round"
            />
          )}

          {coords.length > 0 && (
            <circle
              cx={coords[coords.length - 1].x}
              cy={coords[coords.length - 1].y}
              r="3"
              fill={strokeColor}
            />
          )}
        </svg>

        <div className="mt-1 flex items-center justify-between font-mono text-[10px] tabular-nums text-[#71717A]">
          <span>{firstLabel}</span>
          <span>{midLabel}</span>
          <span>{lastLabel}</span>
        </div>
      </div>
    </div>
  );
}

export interface SparklineProps {
  values: number[];
  color?: string;
  label?: string;
}

export function Sparkline({
  values,
  color = "#38BDF8",
  label = "Trend sparkline",
}: SparklineProps) {
  const width = 84;
  const height = 24;
  const pad = 2;
  const pts = values.length > 1 ? values : [0, values[0] ?? 1];
  const minVal = Math.min(...pts);
  const maxVal = Math.max(...pts, minVal + 1);
  const span = maxVal - minVal || 1;

  const coords = pts.map((val, idx) => {
    const x = pad + (idx / (pts.length - 1)) * (width - pad * 2);
    const y =
      pad + (1 - (val - minVal) / span) * (height - pad * 2);
    return { x, y };
  });

  const line = coords
    .map((c, idx) => `${idx === 0 ? "M" : "L"}${c.x.toFixed(1)},${c.y.toFixed(1)}`)
    .join(" ");
  const area = `${line} L${coords[coords.length - 1].x.toFixed(1)},${(height - pad).toFixed(1)} L${coords[0].x.toFixed(1)},${(height - pad).toFixed(1)} Z`;

  return (
    <svg
      width={width}
      height={height}
      viewBox={`0 0 ${width} ${height}`}
      role="img"
      aria-label={label}
      className="shrink-0"
    >
      <path d={area} fill={color} fillOpacity="0.12" />
      <path
        d={line}
        fill="none"
        stroke={color}
        strokeWidth="1.5"
        strokeLinejoin="round"
        strokeLinecap="round"
      />
    </svg>
  );
}

export interface RadialLoadGaugeProps {
  ratio: number;
  thresholdRatio?: number;
  preempted?: boolean;
}

export function RadialLoadGauge({
  ratio,
  thresholdRatio = 0.85,
  preempted = false,
}: RadialLoadGaugeProps) {
  const clamped = Math.max(0, Math.min(1, Number.isFinite(ratio) ? ratio : 0));
  const pct = Math.round(clamped * 100);
  const radius = 36;
  const circumference = 2 * Math.PI * radius;
  const arcFraction = 0.75; // 270 degree gauge
  const arcLength = circumference * arcFraction;
  const filledLength = arcLength * clamped;

  const strokeColor = preempted
    ? "#F87171"
    : clamped >= thresholdRatio
      ? "#FBBF24"
      : "#34D399";

  return (
    <div className="relative inline-flex h-24 w-24 shrink-0 items-center justify-center">
      <svg
        width="96"
        height="96"
        viewBox="0 0 96 96"
        role="img"
        aria-label={`Host load gauge ${pct}%`}
      >
        <circle
          cx="48"
          cy="48"
          r={radius}
          fill="none"
          stroke="#26262A"
          strokeWidth="7"
          strokeLinecap="round"
          strokeDasharray={`${arcLength} ${circumference}`}
          transform="rotate(135 48 48)"
        />
        <circle
          cx="48"
          cy="48"
          r={radius}
          fill="none"
          stroke={strokeColor}
          strokeWidth="7"
          strokeLinecap="round"
          strokeDasharray={`${filledLength} ${circumference}`}
          transform="rotate(135 48 48)"
        />
      </svg>
      <div className="absolute inset-0 flex flex-col items-center justify-center">
        <span className="font-mono text-lg font-semibold tabular-nums text-[#EDEDED]">
          {pct}%
        </span>
        <span className="font-mono text-[9px] uppercase tracking-wider text-[#71717A]">
          Load
        </span>
      </div>
    </div>
  );
}
