import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import { RefreshCw } from "lucide-react";
import { api } from "./api";
import { InlineSelect } from "./inline-select";
import { compactTokens, heatLevel, heatmapTooltipPosition, localToday, metricValue, summarizeUsage, tokenFields, tokenMetrics, usageBreakdown, usageClient, usageClients, usageSeries, yearCalendar } from "./token-usage.mjs";
import "./token-usage.css";
import { activeInterfaceLanguage, useTranslation } from "./interface-language.mjs";

// Primary: annual activity and its selected date. Secondary: recorded totals and
// trend. Tertiary: source/retention controls. Reuse paper/ink/muted/line/success
// theme tokens, 8/16/24/32 spacing, 14/16/24 type; refresh is the primary action.
function UsageCurve({ series, mode, metric }) {
  const tr = useTranslation();
  const locale = activeInterfaceLanguage();
  const [hover, setHover] = useState(null);
  const width = 960, height = 220, left = 64, top = 16, bottom = 32;
  const max = Math.max(1,...series.map(point => point.value || 0));
  const plotHeight = height - top - bottom;
  const x = index => left + index / Math.max(1,series.length-1) * (width-left-16);
  const y = value => top + plotHeight * (1 - value/max);
  let connected = false;
  const path = series.map((point,index) => {
    if (point.value === null) { connected = false; return ""; }
    const command = `${connected ? "L" : "M"}${x(index)},${y(point.value)}`;
    connected = true;
    return command;
  }).join(" ");
  const areaPath = useMemo(() => {
    const segments = [];
    let current = [];
    const base = y(0);
    for (let i = 0; i < series.length; i++) {
      if (series[i].value === null) {
        if (current.length > 1) segments.push(current);
        current = [];
      } else {
        current.push([x(i), y(series[i].value)]);
      }
    }
    if (current.length > 1) segments.push(current);
    return segments
      .map((pts) =>
        `M${pts[0][0]},${base} ` +
        pts.map(([px, py]) => `L${px},${py}`).join(" ") +
        ` L${pts.at(-1)[0]},${base} Z`,
      )
      .join(" ");
  }, [series, max]);
  const hoveredPoint = hover === null ? null : series[hover];
  const point = typeof hoveredPoint?.value === "number" ? hoveredPoint : null;
  const label = tr(tokenMetrics.find(([key])=>key===metric)?.[1]);
  return <>
    <div className="token-curve-scroll"><svg className="token-curve" viewBox={`0 0 ${width} ${height}`} role="group" aria-label={mode === "weekly" ? tr("每周{0}曲线", label) : mode === "cumulative" ? tr("累计{0}曲线", label) : tr("每日{0}曲线", label)} onMouseLeave={()=>setHover(null)}>
      <defs>
        <linearGradient id="token-curve-fill" x1="0" y1="0" x2="0" y2="1">
          <stop offset="0%" stopColor="var(--success)" stopOpacity="0.18" />
          <stop offset="100%" stopColor="var(--success)" stopOpacity="0.01" />
        </linearGradient>
      </defs>
      {[0,.5,1].map(fraction => <g key={fraction}>
        <line x1={left} x2={width-16} y1={y(max*fraction)} y2={y(max*fraction)} className="token-grid-line" />
        <text x={left-12} y={y(max*fraction)+4} textAnchor="end">{compactTokens(max*fraction, locale)}</text>
      </g>)}
      {areaPath && <path d={areaPath} fill="url(#token-curve-fill)" />}
      {point && <line x1={x(hover)} x2={x(hover)} y1={top} y2={height-bottom} className="token-curve-guide" />}
      <path d={path} className="token-curve-line" />
      {series.map((point,index) => point.value === null ? null : <g key={point.date} onMouseEnter={()=>setHover(index)}>
        <circle cx={x(index)} cy={y(point.value)} r={10} className="token-curve-hit" />
        <circle cx={x(index)} cy={y(point.value)} r={hover===index ? 5 : 2.5} tabIndex={0}
          className="token-curve-dot" role="img" aria-label={tr("{0}，{1} Token", point.date, point.value.toLocaleString(locale))}
          onFocus={()=>setHover(index)} onBlur={()=>setHover(null)} />
      </g>)}
      {[0,Math.floor((series.length-1)/2),series.length-1].filter((n,index,items)=>n>=0&&items.indexOf(n)===index)
        .map(index=><text key={index} x={x(index)} y={height-8} textAnchor={index===0 ? "start" : index===series.length-1 ? "end" : "middle"}>{series[index]?.date.slice(5).replace("-","/")}</text>)}
    </svg></div>
    <p className="token-chart-caption" aria-live="polite">{point ? mode==="weekly" ? tr("{0} 所在周 · {1} Token", point.date, point.value.toLocaleString(locale)) : tr("{0}，{1} Token", point.date, point.value.toLocaleString(locale)) : mode==="cumulative" ? tr("累计曲线汇总所选年份内已记录的 Token。") : tr("无记录的日期留空；周用量汇总该周已有记录。")}</p>
  </>;
}

export function TokenUsagePanel({ onConfirm }) {
  const tr = useTranslation();
  const locale = activeInterfaceLanguage();
  const [data,setData] = useState(null), [error,setError] = useState("");
  const [busy,setBusy] = useState(false);
  const [year,setYear] = useState(""), [metric,setMetric] = useState("total");
  const [model,setModel] = useState("all"), [source,setSource] = useState("all");
  const [client,setClient] = useState("all");
  const [mode,setMode] = useState("daily"), [selected,setSelected] = useState("");
  const [hoveredDate,setHoveredDate] = useState("");
  const generation = useRef(0), pending = useRef(false), mounted = useRef(false);
  const mutationError = useRef(false);
  const heatScroll = useRef(null), activityRef = useRef(null), tooltipRef = useRef(null);
  const hoverTimer = useRef(null);
  const clearHoverSoon = useCallback((date) => {
    clearTimeout(hoverTimer.current);
    hoverTimer.current = setTimeout(() => {
      setHoveredDate((prev) => (prev === date ? "" : prev));
    }, 60);
  }, []);
  const clearHoverNow = useCallback(() => {
    clearTimeout(hoverTimer.current);
    setHoveredDate("");
  }, []);
  const showHover = useCallback((date) => {
    clearTimeout(hoverTimer.current);
    setHoveredDate(date);
  }, []);
  useEffect(() => () => clearTimeout(hoverTimer.current), []);
  const load = useCallback(async (body) => {
    if (pending.current) return;
    pending.current = true;
    const request = ++generation.current;
    setBusy(true);
    try {
      const value = await api("/token-usage",body);
      if (mounted.current && generation.current === request) {
        setData(value);
        if (body || !mutationError.current) { mutationError.current=false; setError(""); }
      }
      return value;
    } catch (e) { if (mounted.current && generation.current===request) { mutationError.current=Boolean(body); setError(e.message); } }
    finally { pending.current=false; if (mounted.current && generation.current===request) setBusy(false); }
  },[]);
  useEffect(() => {
    mounted.current=true;
    load().then(value=>{ if (mounted.current && value?.enabled && value.available) load({action:"refresh"}); });
    const timer=setInterval(()=>{if(!document.hidden)load();},15000);
    return ()=>{mounted.current=false;generation.current++;clearInterval(timer);};
  },[load]);
  const snapshot=data?.snapshot;
  const rows=snapshot?.days || [];
  const today=snapshot?.today || localToday();
  const activeYear=year || today.slice(0,4);
  const loaded=Boolean(data);
  useEffect(()=>{
    const element=heatScroll.current;
    if(element)element.scrollLeft=element.scrollWidth-element.clientWidth;
  },[activeYear,loaded]);
  const years=[...new Set([today.slice(0,4),...rows.map(row=>row.date.slice(0,4))])].sort().reverse();
  const models=[...new Set(rows.map(row=>row.model))].sort();
  const sources=[...new Set(rows.map(row=>row.source))].sort();
  const clients=usageClients.filter(([key])=>rows.some(row=>usageClient(row)===key));
  const days=useMemo(()=>summarizeUsage(snapshot?.days,{model,source,client}),[snapshot,model,source,client]);
  const breakdown=usageBreakdown(rows,{year:activeYear,model,source,client},metric);
  const classifiedTotal=breakdown.reduce((sum,item)=>sum+item.value,0);
  const calendar=useMemo(()=>yearCalendar(activeYear),[activeYear]);
  const yearDays=calendar.map(item=>days.get(item.date)).filter(Boolean);
  const sums=Object.fromEntries([...tokenFields,"requests"].map(field=>[field,yearDays.reduce((sum,day)=>sum+day[field],0)]));
  const total=metricValue(sums,"total");
  const activeDays=yearDays.filter(day=>metricValue(day,"total")>0).length;
  const maximum=Math.max(1,...yearDays.map(day=>metricValue(day,metric)));
  const series=usageSeries(calendar,days,metric,mode,today);
  const chosen=selected && selected.startsWith(activeYear) ? selected : (yearDays.at(-1)?.date || (activeYear===today.slice(0,4)?today:activeYear+"-01-01"));
  const chosenDay=days.get(chosen);
  const activeMetricLabel=tr(tokenMetrics.find(([key])=>key===metric)?.[1]);
  const activeHoverDate=hoveredDate && hoveredDate.startsWith(activeYear) && hoveredDate<=today ? hoveredDate : "";
  const tipDay=activeHoverDate ? days.get(activeHoverDate) : null;
  const tipValue=activeHoverDate ? metricValue(tipDay,metric) : null;
  const tipLevel=activeHoverDate ? heatLevel(tipValue,maximum) : -1;
  useLayoutEffect(()=>{
    const tooltip=tooltipRef.current, activity=activityRef.current;
    if (!activeHoverDate || !tooltip || !activity) return;
    const cell=document.getElementById("token-day-"+activeHoverDate);
    if (!cell) return;
    const activityRect=activity.getBoundingClientRect();
    const cellRect=cell.getBoundingClientRect();
    const scale=activity.offsetWidth>0 ? activityRect.width/activity.offsetWidth : 1;
    const {left,top,arrowLeft,placement}=heatmapTooltipPosition({
      anchor:cellRect,
      container:activityRect,
      tooltip:{width:tooltip.offsetWidth,height:tooltip.offsetHeight},
      viewport:{width:window.innerWidth,height:window.innerHeight},
      scale,
    });
    tooltip.dataset.placement=placement;
    tooltip.style.left=`${left}px`;
    tooltip.style.top=`${top}px`;
    tooltip.style.setProperty("--token-arrow-x",`${arrowLeft}px`);
  },[activeHoverDate,metric,activeYear,model,source,client,tipValue,tipDay?.requests]);
  useEffect(()=>{
    if (!activeHoverDate) return;
    const onKey=(event)=>{ if (event.key==="Escape") clearHoverNow(); };
    window.addEventListener("keydown",onKey);
    window.addEventListener("resize",clearHoverNow);
    return ()=>{
      window.removeEventListener("keydown",onKey);
      window.removeEventListener("resize",clearHoverNow);
    };
  },[activeHoverDate,clearHoverNow]);
  const chartKey=[activeYear,model,source,client,metric,mode].join(":");
  const moveCell=(event,index)=>{
    const delta={ArrowLeft:-7,ArrowRight:7,ArrowUp:-1,ArrowDown:1}[event.key];
    if (!delta) return;
    event.preventDefault();
    const next=calendar[index+delta];
    if (next && next.date<=today) document.getElementById("token-day-"+next.date)?.focus();
  };
  const clear=async()=>{
    if (await onConfirm({title:tr("清除本地用量统计？"),body:tr("清除已保存的 Token 计数，并从现在起重新统计。Claude Code 原始会话、登录和项目保留。"),confirm:tr("清除统计"),danger:true})) await load({action:"clear"});
  };
  return <section className="token-usage" aria-label={tr("Claude 本地用量")}>
    {!data && error && <p className="token-error" role="alert">{tr(error)}<button disabled={busy} onClick={()=>load(undefined)}>{tr("重试")}</button></p>}
    {!data && <p className="token-loading" role="status">{tr("正在读取本地统计…")}</p>}
    {data && <>
      <dl className="token-totals">
        <div><dd>{compactTokens(total, locale)}</dd><dt>{tr("全年已记录 Token")}</dt></div>
        <div><dd>{compactTokens(sums.output_tokens, locale)}</dd><dt>{tr("输出 Token")}</dt></div>
        <div><dd>{sums.requests.toLocaleString(locale)}</dd><dt>{tr("已记录请求")}</dt></div>
        <div><dd>{activeDays.toLocaleString(locale)}<small>{" " + tr("天")}</small></dd><dt>{tr("活跃天数")}</dt></div>
      </dl>
      <section className="token-activity" ref={activityRef} aria-labelledby="token-heatmap-title">
        <div className="token-section-heading"><h3 id="token-heatmap-title">{tr("{0} 年活动", activeYear)}</h3><span>{activeMetricLabel}</span></div>
        <div className="token-heat-scroll" ref={heatScroll} onScroll={clearHoverNow}><div className="token-heatmap" style={{"--token-weeks":calendar.at(-1).column+1}} onPointerLeave={clearHoverNow}>
          {calendar.filter(item=>item.date.endsWith("-01")).map(item=><span className="token-month" key={item.date} style={{gridColumn:item.column+1}}>{new Date(2000, Number(item.date.slice(5,7))-1, 1).toLocaleDateString(locale, {month:"short"})}</span>)}
          {calendar.map((item,index)=>{const value=metricValue(days.get(item.date),metric);const future=item.date>today;return <button key={item.date} id={"token-day-"+item.date}
            className={`token-cell level-${heatLevel(value,maximum)}${future?" token-future":""}`} style={{gridColumn:item.column+1,gridRow:item.row+2}}
            aria-label={future ? tr("{0}，尚未到来", item.date) : value===null ? tr("{0}，无记录", item.date) : tr("{0}，{1} Token", item.date, value.toLocaleString(locale))}
            aria-describedby={activeHoverDate===item.date?"token-heat-tooltip":undefined}
            aria-pressed={chosen===item.date} disabled={future} tabIndex={chosen===item.date || !calendar.some(day=>day.date===chosen)&&index===0?0:-1}
            onPointerEnter={event=>{if(!future && event.pointerType!=="touch")showHover(item.date);}}
            onPointerLeave={event=>{if(event.pointerType!=="touch")clearHoverSoon(item.date);}}
            onClick={()=>setSelected(item.date)}
            onFocus={event=>{setSelected(item.date);if(!future && event.currentTarget.matches(":focus-visible"))showHover(item.date);}}
            onBlur={()=>clearHoverSoon(item.date)}
            onKeyDown={event=>moveCell(event,index)}/>;})}
        </div></div>
        {activeHoverDate && <div id="token-heat-tooltip" ref={tooltipRef} className="token-heat-tooltip" role="tooltip" data-placement="top">
          {tipValue!==null ? <>
            <div className="token-heat-tooltip-main">
              <i className={`token-heat-tooltip-dot level-${tipLevel}`} aria-hidden="true"/>
              <strong>{tr("{0} Token", tipValue.toLocaleString(locale))}</strong>
              {metric!=="total" && <span className="token-heat-tooltip-metric">{activeMetricLabel}</span>}
            </div>
            <div className="token-heat-tooltip-meta">
              <span>{activeHoverDate}</span>
              <span aria-hidden="true">·</span>
              <span>{tr("{0} 次请求", tipDay.requests.toLocaleString(locale))}</span>
            </div>
          </> : <div className="token-heat-tooltip-empty">
            <i className="token-heat-tooltip-dot level--1" aria-hidden="true"/>
            <strong>{activeHoverDate}</strong>
            <span>{tr("无记录")}</span>
          </div>}
        </div>}
        <div className="token-activity-footer">
          <div className="token-day-detail" aria-live="polite"><strong>{chosen}</strong>{chosenDay ? <><span>{tr("{0} Token", metricValue(chosenDay,metric).toLocaleString(locale))}</span><span>{tr("{0} 次请求", chosenDay.requests.toLocaleString(locale))}</span></> : <span>{tr("无记录")}</span>}</div>
          <div className="token-heat-legend"><span><i className="token-cell level--1"/>{tr("无记录")}</span><span>{tr("少")}{[0,1,2,3,4].map(level=><i key={level} className={`token-cell level-${level}`}/>)}{tr("多")}</span></div>
        </div>
      </section>
      <section className="token-trend" aria-labelledby="token-trend-title">
        <div className="token-section-heading"><h3 id="token-trend-title">{tr("用量趋势")}</h3><div className="token-segments" role="group" aria-label={tr("曲线周期")}>{[["daily",tr("每天")],["weekly",tr("每周")],["cumulative",tr("累计总量")]].map(([key,label])=><button key={key} aria-pressed={mode===key} onClick={()=>setMode(key)}>{label}</button>)}</div></div>
        <UsageCurve key={chartKey} series={series} mode={mode} metric={metric}/>
      </section>
      <div className="token-controls-section">
        <div className="token-controls-bar">
          <div className="token-filters">
            <label>{tr("年份")}<InlineSelect inline aria-label={tr("统计年份")} value={activeYear} onValueChange={setYear}>{years.map(value=><option key={value} value={value}>{tr("{0} 年", value)}</option>)}</InlineSelect></label>
            <label>{tr("统计口径")}<InlineSelect inline aria-label={tr("统计口径")} value={metric} onValueChange={setMetric}>{tokenMetrics.map(([key,label])=><option key={key} value={key}>{tr(label)}</option>)}</InlineSelect></label>
            {models.length>0 && <label>{tr("模型")}<InlineSelect inline aria-label={tr("筛选模型")} value={model} onValueChange={setModel}><option value="all">{tr("全部模型")}</option>{models.map(value=><option key={value} value={value}>{value}</option>)}</InlineSelect></label>}
            {sources.length>0 && <label>{tr("日志来源")}<InlineSelect inline aria-label={tr("筛选日志来源")} value={source} onValueChange={setSource}><option value="all">{tr("全部来源")}</option>{sources.map(value=><option key={value} value={value}>{data.sources?.[value] || tr("未知配置")}</option>)}</InlineSelect></label>}
            {clients.length>0 && <label>{tr("运行入口")}<InlineSelect inline aria-label={tr("筛选运行入口")} value={client} onValueChange={setClient}><option value="all">{tr("全部入口")}</option>{clients.map(([key,label])=><option key={key} value={key}>{tr(label)}</option>)}</InlineSelect></label>}
          </div>
          <button className="token-refresh" disabled={busy || !data?.enabled || !data?.available} onClick={()=>load({action:"refresh"})}><RefreshCw size={14} className={busy?"token-spinning":""}/> {busy?tr("正在读取…"):tr("刷新统计")}</button>
        </div>
        {error && <p className="token-error" role="alert">{tr(error)}<button disabled={busy} onClick={()=>load(data?.enabled && data?.available?{action:"refresh"}:undefined)}>{tr("重试")}</button></p>}
        {!data.available && <p className="token-notice" role="status">{tr("环境尚未就绪，显示上次保存的统计。启动环境并完成组件更新后可刷新。")}</p>}
        {!data.enabled && <p className="token-notice" role="status">{tr("统计已暂停，已保存的计数继续保留。")}</p>}
        {snapshot?.pending && <p className="token-notice" role="status">{tr("部分记录尚未读完，将在后续采集中继续处理。")}</p>}
        {snapshot?.invalid_records>0 && <p className="token-notice" role="status">{tr("有 {0} 条记录无法解析，当前统计可能不完整。", snapshot.invalid_records.toLocaleString(locale))}</p>}
        {rows.length===0 && <p className="token-empty">{tr("尚无可统计的 Token 记录。运行 Claude Code 或 Desktop Code 后刷新；已有历史会从仍保留的日志中读取。")}</p>}
      </div>
      {breakdown.length>0 && <section className="token-breakdown" aria-labelledby="token-breakdown-title">
        <div className="token-section-heading"><h3 id="token-breakdown-title">{tr("按运行入口分布")}</h3><span>{tr("{0} 年", activeYear)} · {tr(tokenMetrics.find(([key])=>key===metric)?.[1])}</span></div>
        <table aria-label={tr("运行入口用量")}><thead><tr><th scope="col">{tr("入口")}</th><th scope="col">{tr("Token / 占比")}</th><th scope="col">{tr("请求")}</th></tr></thead>
          <tbody>{breakdown.map(item=>{const share=classifiedTotal>0?item.value/classifiedTotal*100:0;const percent=share.toLocaleString(locale,{minimumFractionDigits:1,maximumFractionDigits:1});return <tr key={item.client}>
            <th scope="row"><button onClick={()=>setClient(item.client)} aria-label={tr("只看{0}", tr(usageClients.find(([key])=>key===item.client)?.[1]))}>{tr(usageClients.find(([key])=>key===item.client)?.[1])}</button><div className="token-client-track" aria-hidden="true"><span style={{width:`${share}%`}}/></div></th>
            <td aria-label={tr("{0} Token，占比 {1}%", item.value.toLocaleString(locale), percent)}>{compactTokens(item.value, locale)}<small>{percent}%</small></td><td>{item.requests.toLocaleString(locale)}</td>
          </tr>;})}</tbody></table>
      </section>}
      <details className="token-settings"><summary>{tr("统计范围与隐私")}</summary>
        <p>{tr("仅提取时间、模型、入口分类及四类 Token 计数，不保存对话、代码或密钥。总量包含输入、输出、缓存读取和缓存写入；它不能直接换算成订阅剩余额度或实际费用。")}</p>
        <p>{snapshot?.timezone ? tr("采集默认与托管账号配置中的标准会话记录，按运行环境的本地日期统计（{0}）。日志来源表示配置目录，不代表实际扣费账号。自定义配置、CCS、其他设备及已删除或未保存的日志暂不覆盖。", snapshot.timezone) : tr("采集默认与托管账号配置中的标准会话记录，按运行环境的本地日期统计。日志来源表示配置目录，不代表实际扣费账号。自定义配置、CCS、其他设备及已删除或未保存的日志暂不覆盖。")}</p>
        <p>{tr("运行入口依据每条用量记录中的客户端标识，表示请求的发起入口，不代表实际执行机器。缺少标识、无法识别或同一请求的标识冲突时归入“未知入口”。升级前已采集但原日志已删除的计数继续保留，无法补分入口。")}</p>
        <p>{tr("工作台运行、环境就绪且已解锁时约每分钟采集一次。暂停后停止读取，重新启用会补读仍保留的日志。")}</p>
        <div className="token-settings-actions"><label className="check-line"><input type="checkbox" checked={data.enabled} disabled={busy} onChange={event=>load({action:"configure",enabled:event.target.checked})}/>{tr("启用本地统计")}</label><button disabled={busy || !data.available} onClick={clear}>{tr("清除统计")}</button></div>
      </details>
      <p className="token-updated">{snapshot?.updated_at?tr("上次采集：{0}", new Date(snapshot.updated_at*1000).toLocaleString(locale)):tr("尚未完成采集")}{data.cutoff>0?" · " + tr("仅统计 {0} 之后的请求", new Date(data.cutoff*1000).toLocaleString(locale)):""}</p>
    </>}
  </section>;
}
