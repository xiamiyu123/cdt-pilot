import { useCallback, useEffect, useState } from 'react'
import type { CSSProperties } from 'react'
import { ArrowDown, ArrowUp, Globe2, KeyRound, Layers, Link2, Play, Plus, RefreshCw, Save, Trash2, X } from 'lucide-react'
import { api } from './api'
import type { Account } from './types'

type ToastTone = 'success' | 'error' | 'info'

interface PoolMember {
  account_id: number
  position: number
  shift_value: number
  consecutive_failures?: number
}

interface Pool {
  id: number
  name: string
  mode: 'relay' | 'balance' | 'shift'
  enabled: boolean
  active_account_id: number
  balance_interval_hours: number
  balance_delta_gb: number
  shift_period: 'daily' | 'monthly'
  stop_standby: boolean
  max_start_failures: number
  probe_port: number
  global_fused?: boolean
  members: PoolMember[]
}

interface DDNSRecord {
  id: number
  name: string
  zone_id: string
  api_token?: string
  token_configured?: boolean
  record_type: 'A' | 'AAAA'
  proxied: boolean
  ttl: number
  probe_port: number
  target_type: 'pool' | 'account'
  target_id: number
  enabled: boolean
  last_ip?: string
  last_error?: string
}

interface KomariConfig {
  enabled: boolean
  base_url: string
  api_key?: string
  api_key_configured?: boolean
}

interface KomariNode {
  uuid: string
  name: string
}

interface KomariBinding {
  account_id: number
  node_uuid: string
  node_name?: string
  sync_limit: boolean
  enabled: boolean
  last_synced_gb?: number
  last_error?: string
}

const emptyPoolDraft = (): Pool => ({
  id: 0,
  name: '',
  mode: 'relay',
  enabled: true,
  active_account_id: 0,
  balance_interval_hours: 3,
  balance_delta_gb: 10,
  shift_period: 'daily',
  stop_standby: true,
  max_start_failures: 3,
  probe_port: 0,
  members: [],
})

const emptyDdnsDraft = (): DDNSRecord => ({
  id: 0,
  name: '',
  zone_id: '',
  api_token: '',
  token_configured: false,
  record_type: 'A',
  proxied: false,
  ttl: 60,
  probe_port: 0,
  target_type: 'pool',
  target_id: 0,
  enabled: true,
})

function distributeDailyHours(members: PoolMember[]): PoolMember[] {
  if (members.length === 0) return members
  const base = Math.max(1, Math.floor(24 / members.length))
  return members.map((m, idx) => ({
    ...m,
    position: idx,
    shift_value: idx === members.length - 1 ? Math.max(1, 24 - base * (members.length - 1)) : base,
  }))
}

function normalizePositions(members: PoolMember[]): PoolMember[] {
  return members.map((m, idx) => ({ ...m, position: idx }))
}

export default function PilotModal({
  accounts,
  initialTab,
  enabledExtensions,
  onClose,
  notify,
}: {
  accounts: Account[]
  initialTab?: 'pools' | 'ddns' | 'komari'
  enabledExtensions?: string[]
  onClose: () => void
  notify: (message: string, tone?: ToastTone) => void
}) {
  const activeExts: Array<'pools' | 'ddns' | 'komari'> =
    enabledExtensions && enabledExtensions.length > 0
      ? enabledExtensions.filter((e): e is 'pools' | 'ddns' | 'komari' => e === 'pools' || e === 'ddns' || e === 'komari')
      : ['pools', 'ddns', 'komari']
  const hasPools = activeExts.includes('pools')
  const hasDDNS = activeExts.includes('ddns')
  const hasKomari = activeExts.includes('komari')

  const resolveTab = useCallback((): 'pools' | 'ddns' | 'komari' => {
    if (initialTab && activeExts.includes(initialTab)) return initialTab
    return activeExts[0] ?? 'pools'
  }, [initialTab, activeExts.join(',')])

  const [tab, setTab] = useState<'pools' | 'ddns' | 'komari'>(resolveTab)
  useEffect(() => {
    setTab(resolveTab())
  }, [resolveTab])

  const [pools, setPools] = useState<Pool[]>([])
  const [ddnsList, setDdnsList] = useState<DDNSRecord[]>([])
  const [defaultTokenConfigured, setDefaultTokenConfigured] = useState(false)
  const [defaultTokenInput, setDefaultTokenInput] = useState('')
  const [komariCfg, setKomariCfg] = useState<KomariConfig>({ enabled: false, base_url: 'http://127.0.0.1:25774' })
  const [komariNodes, setKomariNodes] = useState<KomariNode[]>([])
  const [bindings, setBindings] = useState<KomariBinding[]>([])
  const [busy, setBusy] = useState(false)

  const [poolDraft, setPoolDraft] = useState<Pool>(emptyPoolDraft)
  const [ddnsDraft, setDdnsDraft] = useState<DDNSRecord>(emptyDdnsDraft)
  const [bindingDraft, setBindingDraft] = useState<KomariBinding>({
    account_id: accounts[0]?.id ?? 0,
    node_uuid: '',
    node_name: '',
    sync_limit: true,
    enabled: true,
  })

  const loadAll = useCallback(async () => {
    try {
      const [pRes, dRes, dCfg, kCfg, bRes] = await Promise.all([
        hasPools ? api<{ pools: Pool[] }>('/api/v1/pilot/pools') : Promise.resolve({ pools: [] as Pool[] }),
        hasDDNS ? api<{ records: DDNSRecord[] }>('/api/v1/pilot/ddns') : Promise.resolve({ records: [] as DDNSRecord[] }),
        hasDDNS ? api<{ default_token_configured: boolean }>('/api/v1/extensions/ddns/config') : Promise.resolve({ default_token_configured: false }),
        hasKomari ? api<KomariConfig>('/api/v1/pilot/komari/config') : Promise.resolve({ enabled: false, base_url: 'http://127.0.0.1:25774' } as KomariConfig),
        hasKomari ? api<{ bindings: KomariBinding[] }>('/api/v1/pilot/komari/bindings') : Promise.resolve({ bindings: [] as KomariBinding[] }),
      ])
      setPools(pRes.pools ?? [])
      setDdnsList(dRes.records ?? [])
      setDefaultTokenConfigured(Boolean(dCfg.default_token_configured))
      setKomariCfg(kCfg)
      setBindings(bRes.bindings ?? [])
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载 Pilot 配置失败', 'error')
    }
  }, [hasPools, hasDDNS, hasKomari, notify])

  useEffect(() => {
    void loadAll()
  }, [loadAll])

  const accountLabel = (id: number) => {
    const a = accounts.find((item) => item.id === id)
    if (!a) return `#${id}`
    return a.remark ? `${a.remark} (#${a.id})` : `${a.region_id} / ${a.instance_id || `#${a.id}`}`
  }

  const togglePoolMember = (accountId: number) => {
    setPoolDraft((prev) => {
      const exists = prev.members.some((m) => m.account_id === accountId)
      const next = exists
        ? prev.members.filter((m) => m.account_id !== accountId)
        : [...prev.members, { account_id: accountId, position: prev.members.length, shift_value: prev.shift_period === 'monthly' ? 10 : 12 }]
      if (prev.mode === 'shift' && prev.shift_period === 'daily') {
        return { ...prev, members: distributeDailyHours(next) }
      }
      return { ...prev, members: normalizePositions(next) }
    })
  }

  const moveMember = (index: number, delta: -1 | 1) => {
    setPoolDraft((prev) => {
      const nextIdx = index + delta
      if (nextIdx < 0 || nextIdx >= prev.members.length) return prev
      const copy = [...prev.members]
      ;[copy[index], copy[nextIdx]] = [copy[nextIdx], copy[index]]
      return { ...prev, members: normalizePositions(copy) }
    })
  }

  const updateMemberShift = (index: number, value: number) => {
    setPoolDraft((prev) => {
      const copy = [...prev.members]
      copy[index] = { ...copy[index], shift_value: Math.max(1, value || 1) }
      return { ...prev, members: copy }
    })
  }

  const runAction = async (fn: () => Promise<void>) => {
    setBusy(true)
    try {
      await fn()
    } catch (err) {
      notify(err instanceof Error ? err.message : '操作失败', 'error')
    } finally {
      setBusy(false)
    }
  }

  const savePool = () => {
    if (!poolDraft.name.trim()) return notify('请填写流量池名称', 'error')
    if (poolDraft.members.length === 0) return notify('请至少选择一个成员账号', 'error')
    if (poolDraft.mode === 'shift' && poolDraft.shift_period === 'daily' && poolDraft.members.length > 1) {
      const priorSum = poolDraft.members.slice(0, -1).reduce((acc, m) => acc + Math.max(1, m.shift_value || 1), 0)
      if (priorSum >= 24) {
        return notify('日换班前序成员工时之和已 ≥ 24 小时，后续成员将永远无法轮到，请调小工时', 'error')
      }
    }
    void runAction(async () => {
      const endpoint = poolDraft.id > 0 ? `/api/v1/pilot/pools/${poolDraft.id}` : '/api/v1/pilot/pools'
      const payload: Pool = {
        ...poolDraft,
        members: normalizePositions(poolDraft.members),
      }
      await api(endpoint, { method: poolDraft.id > 0 ? 'PUT' : 'POST', body: JSON.stringify(payload) })
      notify('流量池已保存', 'success')
      setPoolDraft(emptyPoolDraft())
      await loadAll()
    })
  }

  const saveDefaultDDNSToken = () => {
    const trimmed = defaultTokenInput.trim()
    if (!trimmed) return notify('请输入 Cloudflare API Token', 'error')
    void runAction(async () => {
      await api('/api/v1/extensions/ddns/config', { method: 'PUT', body: JSON.stringify({ api_token: trimmed, clear: false }) })
      setDefaultTokenConfigured(true)
      setDefaultTokenInput('')
      notify('全局 Cloudflare API 密钥已保存', 'success')
    })
  }

  const clearDefaultDDNSToken = () => {
    void runAction(async () => {
      await api('/api/v1/extensions/ddns/config', { method: 'PUT', body: JSON.stringify({ clear: true }) })
      setDefaultTokenConfigured(false)
      setDefaultTokenInput('')
      notify('已清除全局 Cloudflare API 密钥', 'success')
    })
  }

  const saveDDNS = () => {
    if (!ddnsDraft.name.trim() || !ddnsDraft.zone_id.trim()) return notify('请填写域名和 Zone ID', 'error')
    if (ddnsDraft.target_id <= 0) return notify('请选择绑定目标', 'error')
    if (ddnsDraft.id === 0 && !defaultTokenConfigured && !(ddnsDraft.api_token || '').trim()) {
      return notify('请先配置全局 Cloudflare API Token 或为此记录单独填写 Token', 'error')
    }
    void runAction(async () => {
      const endpoint = ddnsDraft.id > 0 ? `/api/v1/pilot/ddns/${ddnsDraft.id}` : '/api/v1/pilot/ddns'
      await api(endpoint, { method: ddnsDraft.id > 0 ? 'PUT' : 'POST', body: JSON.stringify(ddnsDraft) })
      notify('DDNS 记录已保存', 'success')
      setDdnsDraft(emptyDdnsDraft())
      await loadAll()
    })
  }

  const saveKomari = () => {
    void runAction(async () => {
      await api('/api/v1/pilot/komari/config', { method: 'PUT', body: JSON.stringify(komariCfg) })
      notify('Komari 连接配置已保存', 'success')
      await loadAll()
    })
  }

  const fetchKomariNodes = () => {
    void runAction(async () => {
      const res = await api<{ nodes: KomariNode[] }>('/api/v1/pilot/komari/nodes')
      setKomariNodes(res.nodes ?? [])
      notify(`已获取 ${res.nodes?.length ?? 0} 个 Komari 节点`, 'success')
    })
  }

  const saveBinding = () => {
    if (!bindingDraft.account_id || !bindingDraft.node_uuid.trim()) return notify('请选择账号和 Komari 节点 UUID', 'error')
    void runAction(async () => {
      const matched = komariNodes.find((n) => n.uuid === bindingDraft.node_uuid)
      await api('/api/v1/pilot/komari/bindings', {
        method: 'POST',
        body: JSON.stringify({ ...bindingDraft, node_name: matched?.name || bindingDraft.node_name }),
      })
      notify('Komari 节点绑定已保存', 'success')
      await loadAll()
    })
  }

  const selectStyle: CSSProperties = {
    width: '100%',
    height: 44,
    padding: '0 14px',
    borderRadius: 12,
    border: '1px solid var(--line)',
    background: 'var(--surface)',
    color: 'var(--ink)',
    fontSize: 13,
    boxSizing: 'border-box',
  }

  return (
    <div className="modal-layer" role="dialog" aria-modal="true" aria-label="CDT-Pilot 调度与联动">
      <div className="modal-scrim" onClick={onClose} />
      <section className="settings-panel">
        <header>
          <div>
            <p className="eyebrow">CDT-PILOT ORCHESTRATION</p>
            <h2>多账号轮替 · CF DDNS · Komari 融合</h2>
          </div>
          <button className="icon-button" aria-label="关闭" onClick={onClose}><X size={18} /></button>
        </header>

        <nav className="settings-tabs">
          {hasPools && (
            <button className={tab === 'pools' ? 'active' : ''} onClick={() => setTab('pools')}>
              <Layers size={16} />流量池轮替 ({pools.length})
            </button>
          )}
          {hasDDNS && (
            <button className={tab === 'ddns' ? 'active' : ''} onClick={() => setTab('ddns')}>
              <Globe2 size={16} />Cloudflare DDNS ({ddnsList.length})
            </button>
          )}
          {hasKomari && (
            <button className={tab === 'komari' ? 'active' : ''} onClick={() => setTab('komari')}>
              <Link2 size={16} />Komari 节点校准 ({bindings.length})
            </button>
          )}
        </nav>

        <div className="settings-content">
          {tab === 'pools' && (
            <div style={{ display: 'grid', gap: 18 }}>
              <div className="glass-card" style={{ padding: 20 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
                  <h3 style={{ margin: 0 }}>{poolDraft.id ? `编辑流量池 #${poolDraft.id}` : '新建流量池'}</h3>
                  {poolDraft.id > 0 && (
                    <button className="button button--secondary" onClick={() => setPoolDraft(emptyPoolDraft())}>取消编辑</button>
                  )}
                </div>
                <div className="form-grid">
                  <div className="field">
                    <label>名称</label>
                    <input style={selectStyle} value={poolDraft.name} onChange={(e) => setPoolDraft({ ...poolDraft, name: e.target.value })} placeholder="例如 HK-CDT-Pool" />
                  </div>
                  <div className="field">
                    <label>调度模式</label>
                    <select style={selectStyle} value={poolDraft.mode} onChange={(e) => setPoolDraft({ ...poolDraft, mode: e.target.value as Pool['mode'] })}>
                      <option value="relay">接力耗尽（超限/故障才切）</option>
                      <option value="balance">流量均衡（整点比差值）</option>
                      <option value="shift">联合换班（按时/按天）</option>
                    </select>
                  </div>
                  {poolDraft.mode === 'balance' && (
                    <>
                      <div className="field">
                        <label>评估周期（小时）</label>
                        <select style={selectStyle} value={poolDraft.balance_interval_hours} onChange={(e) => setPoolDraft({ ...poolDraft, balance_interval_hours: Number(e.target.value) })}>
                          {[1, 3, 6, 12, 24].map((h) => <option key={h} value={h}>{h} 小时</option>)}
                        </select>
                      </div>
                      <div className="field">
                        <label>切换差值（GB）</label>
                        <input style={selectStyle} type="number" min={1} value={poolDraft.balance_delta_gb} onChange={(e) => setPoolDraft({ ...poolDraft, balance_delta_gb: Number(e.target.value) })} />
                      </div>
                    </>
                  )}
                  {poolDraft.mode === 'shift' && (
                    <div className="field">
                      <label>排班周期</label>
                      <select style={selectStyle} value={poolDraft.shift_period} onChange={(e) => setPoolDraft({ ...poolDraft, shift_period: e.target.value as Pool['shift_period'] })}>
                        <option value="daily">一天一轮（按工时）</option>
                        <option value="monthly">一月一轮（按天数）</option>
                      </select>
                    </div>
                  )}
                  <div className="field">
                    <label>切流前 TCP 探活端口（0=不探活）</label>
                    <input style={selectStyle} type="number" min={0} max={65535} value={poolDraft.probe_port} onChange={(e) => setPoolDraft({ ...poolDraft, probe_port: Number(e.target.value) })} />
                  </div>
                  <div className="field">
                    <label>连续拉起失败转移阈值</label>
                    <input style={selectStyle} type="number" min={1} max={10} value={poolDraft.max_start_failures} onChange={(e) => setPoolDraft({ ...poolDraft, max_start_failures: Number(e.target.value) })} />
                  </div>
                </div>

                <div style={{ marginTop: 16 }}>
                  <div className="muted" style={{ fontSize: 12, marginBottom: 8 }}>选择池成员（点击加入/移出，下方可调整顺序与排班时长）：</div>
                  <div style={{ display: 'flex', gap: 8, flexWrap: 'wrap' }}>
                    {accounts.length === 0 && <span className="muted" style={{ fontSize: 12 }}>请先在「设置 → 实例」中添加阿里云账号。</span>}
                    {accounts.map((a) => {
                      const selected = poolDraft.members.some((m) => m.account_id === a.id)
                      return (
                        <button
                          key={a.id}
                          type="button"
                          className={`button ${selected ? 'button--primary' : 'button--secondary'}`}
                          onClick={() => togglePoolMember(a.id)}
                        >
                          {selected ? '✓ ' : '+ '}{accountLabel(a.id)}
                        </button>
                      )
                    })}
                  </div>
                </div>

                {poolDraft.members.length > 0 && (
                  <div style={{ marginTop: 14, display: 'grid', gap: 8 }}>
                    {poolDraft.members.map((m, idx) => (
                      <div key={m.account_id} style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', gap: 10, padding: '8px 12px', borderRadius: 10, border: '1px solid var(--line)', background: 'var(--surface)' }}>
                        <span style={{ fontSize: 13 }}>
                          <strong>#{idx + 1}</strong> {accountLabel(m.account_id)}
                        </span>
                        <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                          {poolDraft.mode === 'shift' && (
                            <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 12 }}>
                              {poolDraft.shift_period === 'monthly' ? '当班天数' : '当班工时(h)'}
                              <input
                                type="number"
                                min={1}
                                max={poolDraft.shift_period === 'monthly' ? 31 : 24}
                                value={m.shift_value}
                                onChange={(e) => updateMemberShift(idx, Number(e.target.value))}
                                style={{ width: 68, height: 32, padding: '0 8px', borderRadius: 8, border: '1px solid var(--line)', background: 'var(--surface-raised)', color: 'var(--ink)' }}
                              />
                            </label>
                          )}
                          <button type="button" className="icon-button" disabled={idx === 0} aria-label="上移" onClick={() => moveMember(idx, -1)}><ArrowUp size={14} /></button>
                          <button type="button" className="icon-button" disabled={idx === poolDraft.members.length - 1} aria-label="下移" onClick={() => moveMember(idx, 1)}><ArrowDown size={14} /></button>
                        </div>
                      </div>
                    ))}
                  </div>
                )}

                <div style={{ marginTop: 18, display: 'flex', gap: 18, alignItems: 'center', flexWrap: 'wrap' }}>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={poolDraft.stop_standby} onChange={(e) => setPoolDraft({ ...poolDraft, stop_standby: e.target.checked })} />
                    切流后自动停机待机成员
                  </label>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={poolDraft.enabled} onChange={(e) => setPoolDraft({ ...poolDraft, enabled: e.target.checked })} />
                    启用池调度
                  </label>
                  <button className="button button--primary" disabled={busy} onClick={savePool}>
                    <Plus size={15} />保存流量池
                  </button>
                </div>
              </div>

              {pools.map((p) => (
                <div key={p.id} className="glass-card" style={{ padding: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                  <div>
                    <strong>{p.name}</strong> · <span className="muted">{p.mode}</span> · 当班：{p.active_account_id ? accountLabel(p.active_account_id) : '未指定'}
                    {!p.enabled && <span className="muted" style={{ marginLeft: 8 }}>[已停用]</span>}
                    {p.global_fused && <span style={{ color: '#ef4444', marginLeft: 8 }}>[全局熔断]</span>}
                    <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                      成员：{p.members.map((m) => p.mode === 'shift' ? `${accountLabel(m.account_id)}(${m.shift_value}${p.shift_period === 'monthly' ? '天' : 'h'})` : accountLabel(m.account_id)).join(' → ')}
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button
                      className="button button--secondary"
                      disabled={busy}
                      onClick={() => void runAction(async () => {
                        const res = await api<{ message?: string }>(`/api/v1/pilot/pools/${p.id}/evaluate`, { method: 'POST' })
                        notify(res.message || '已提交后台评估', 'info')
                        await loadAll()
                      })}
                    >
                      <Play size={14} />立即评估
                    </button>
                    <button className="button button--secondary" disabled={busy} onClick={() => setPoolDraft({ ...p, members: normalizePositions(p.members) })}>编辑</button>
                    <button
                      className="button button--secondary"
                      disabled={busy}
                      onClick={() => void runAction(async () => {
                        await api(`/api/v1/pilot/pools/${p.id}`, { method: 'DELETE' })
                        notify('流量池已删除', 'success')
                        if (poolDraft.id === p.id) setPoolDraft(emptyPoolDraft())
                        await loadAll()
                      })}
                    >
                      <Trash2 size={14} />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {tab === 'ddns' && (
            <div style={{ display: 'grid', gap: 18 }}>
              <div className="glass-card" style={{ padding: 20 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 10, gap: 10, flexWrap: 'wrap' }}>
                  <div style={{ display: 'flex', alignItems: 'center', gap: 8 }}>
                    <KeyRound size={16} />
                    <h3 style={{ margin: 0 }}>Cloudflare API 密钥</h3>
                    <span className={`ext-badge ${defaultTokenConfigured ? 'ext-badge--active' : ''}`}>
                      {defaultTokenConfigured ? '已配置全局密钥' : '未配置'}
                    </span>
                  </div>
                  <span className="muted" style={{ fontSize: 12 }}>作为全部 DDNS 记录的默认 Token，各记录也可单独覆盖</span>
                </div>
                <div style={{ display: 'flex', gap: 10, alignItems: 'flex-end', flexWrap: 'wrap' }}>
                  <div className="field" style={{ flex: 1, minWidth: 240 }}>
                    <label>{defaultTokenConfigured ? '更新全局 API Token（已加密保存）' : '输入全局 Cloudflare API Token'}</label>
                    <input
                      style={selectStyle}
                      type="password"
                      value={defaultTokenInput}
                      onChange={(e) => setDefaultTokenInput(e.target.value)}
                      placeholder={defaultTokenConfigured ? '输入新 Token 以覆盖旧密钥' : '粘贴 Zone:DNS:Edit Token'}
                    />
                  </div>
                  <button className="button button--primary" disabled={busy} onClick={saveDefaultDDNSToken}>保存密钥</button>
                  {defaultTokenConfigured && (
                    <button className="button button--secondary" disabled={busy} onClick={clearDefaultDDNSToken}>清除</button>
                  )}
                </div>
              </div>

              <div className="glass-card" style={{ padding: 20 }}>
                <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', marginBottom: 16 }}>
                  <h3 style={{ margin: 0 }}>{ddnsDraft.id ? `编辑 DDNS #${ddnsDraft.id}` : '添加 Cloudflare DDNS 记录'}</h3>
                  {ddnsDraft.id > 0 && (
                    <button className="button button--secondary" onClick={() => setDdnsDraft(emptyDdnsDraft())}>取消编辑</button>
                  )}
                </div>
                <div className="form-grid">
                  <div className="field">
                    <label>域名记录</label>
                    <input style={selectStyle} value={ddnsDraft.name} onChange={(e) => setDdnsDraft({ ...ddnsDraft, name: e.target.value })} placeholder="hk.example.com" />
                  </div>
                  <div className="field">
                    <label>Cloudflare Zone ID</label>
                    <input style={selectStyle} value={ddnsDraft.zone_id} onChange={(e) => setDdnsDraft({ ...ddnsDraft, zone_id: e.target.value })} />
                  </div>
                  <div className="field">
                    <label>{ddnsDraft.token_configured ? '独立 API Token（已配置，留空保持不变）' : '独立 API Token（可选，留空使用全局密钥）'}</label>
                    <input style={selectStyle} type="password" value={ddnsDraft.api_token || ''} onChange={(e) => setDdnsDraft({ ...ddnsDraft, api_token: e.target.value })} placeholder={ddnsDraft.token_configured ? '已配置独立密钥，留空保持不变' : (defaultTokenConfigured ? '留空将沿用上方全局密钥' : '未配全局密钥，请填写 DNS Edit Token')} />
                  </div>
                  <div className="field">
                    <label>记录类型</label>
                    <select style={selectStyle} value={ddnsDraft.record_type} onChange={(e) => setDdnsDraft({ ...ddnsDraft, record_type: e.target.value as 'A' | 'AAAA' })}>
                      <option value="A">A (IPv4)</option>
                      <option value="AAAA">AAAA (IPv6)</option>
                    </select>
                  </div>
                  <div className="field">
                    <label>绑定对象类型</label>
                    <select style={selectStyle} value={ddnsDraft.target_type} onChange={(e) => setDdnsDraft({ ...ddnsDraft, target_type: e.target.value as 'pool' | 'account', target_id: 0 })}>
                      <option value="pool">流量池</option>
                      <option value="account">单个账号</option>
                    </select>
                  </div>
                  <div className="field">
                    <label>绑定目标</label>
                    <select style={selectStyle} value={ddnsDraft.target_id} onChange={(e) => setDdnsDraft({ ...ddnsDraft, target_id: Number(e.target.value) })}>
                      <option value={0}>请选择</option>
                      {ddnsDraft.target_type === 'pool'
                        ? pools.map((p) => <option key={p.id} value={p.id}>{p.name} (#{p.id})</option>)
                        : accounts.map((a) => <option key={a.id} value={a.id}>{accountLabel(a.id)}</option>)}
                    </select>
                  </div>
                  <div className="field">
                    <label>TTL（秒）</label>
                    <input style={selectStyle} type="number" min={1} value={ddnsDraft.ttl} onChange={(e) => setDdnsDraft({ ...ddnsDraft, ttl: Number(e.target.value) })} />
                  </div>
                  <div className="field">
                    <label>TCP 探活端口（0=关闭）</label>
                    <input style={selectStyle} type="number" min={0} max={65535} value={ddnsDraft.probe_port} onChange={(e) => setDdnsDraft({ ...ddnsDraft, probe_port: Number(e.target.value) })} />
                  </div>
                </div>
                <div style={{ marginTop: 18, display: 'flex', gap: 18, alignItems: 'center', flexWrap: 'wrap' }}>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={ddnsDraft.proxied} onChange={(e) => setDdnsDraft({ ...ddnsDraft, proxied: e.target.checked })} />
                    小黄云代理（代理节点建议关闭）
                  </label>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={ddnsDraft.enabled} onChange={(e) => setDdnsDraft({ ...ddnsDraft, enabled: e.target.checked })} />
                    启用自动同步
                  </label>
                  <button className="button button--primary" disabled={busy} onClick={saveDDNS}>
                    <Save size={15} />保存记录
                  </button>
                </div>
              </div>

              {ddnsList.map((r) => (
                <div key={r.id} className="glass-card" style={{ padding: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                  <div>
                    <strong>{r.name}</strong> ({r.record_type}) → <code>{r.last_ip || '未同步'}</code>
                    {!r.enabled && <span className="muted" style={{ marginLeft: 8 }}>[已停用]</span>}
                    <div className="muted" style={{ fontSize: 12 }}>
                      目标：{r.target_type} #{r.target_id} · TTL {r.ttl}s {r.last_error ? `· 错误: ${r.last_error}` : ''}
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button
                      className="button button--secondary"
                      disabled={busy}
                      onClick={() => void runAction(async () => {
                        await api(`/api/v1/pilot/ddns/${r.id}/sync`, { method: 'POST' })
                        notify('DDNS 已同步', 'success')
                        await loadAll()
                      })}
                    >
                      <RefreshCw size={14} />立即同步
                    </button>
                    <button className="button button--secondary" disabled={busy} onClick={() => setDdnsDraft({ ...r, api_token: '' })}>编辑</button>
                    <button
                      className="button button--secondary"
                      disabled={busy}
                      onClick={() => void runAction(async () => {
                        await api(`/api/v1/pilot/ddns/${r.id}`, { method: 'DELETE' })
                        notify('DDNS 记录已删除', 'success')
                        if (ddnsDraft.id === r.id) setDdnsDraft(emptyDdnsDraft())
                        await loadAll()
                      })}
                    >
                      <Trash2 size={14} />
                    </button>
                  </div>
                </div>
              ))}
            </div>
          )}

          {tab === 'komari' && (
            <div style={{ display: 'grid', gap: 18 }}>
              <div className="glass-card" style={{ padding: 20 }}>
                <h3 style={{ margin: '0 0 16px' }}>Komari 探针连接（原生流量条官方校准）</h3>
                <div className="form-grid">
                  <div className="field">
                    <label>Komari 地址</label>
                    <input style={selectStyle} value={komariCfg.base_url} onChange={(e) => setKomariCfg({ ...komariCfg, base_url: e.target.value })} placeholder="http://127.0.0.1:25774" />
                  </div>
                  <div className="field">
                    <label>Komari API Key（留空保持原值）</label>
                    <input style={selectStyle} type="password" value={komariCfg.api_key || ''} onChange={(e) => setKomariCfg({ ...komariCfg, api_key: e.target.value })} placeholder={komariCfg.api_key_configured ? '已加密保存' : 'Komari 后台 API Key'} />
                  </div>
                </div>
                <div style={{ marginTop: 18, display: 'flex', gap: 12, alignItems: 'center', flexWrap: 'wrap' }}>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={komariCfg.enabled} onChange={(e) => setKomariCfg({ ...komariCfg, enabled: e.target.checked })} />
                    自动将阿里云 CDT 官方流量校准到 Komari 绑定节点
                  </label>
                  <button className="button button--primary" disabled={busy} onClick={saveKomari}><Save size={15} />保存连接</button>
                  <button className="button button--secondary" disabled={busy} onClick={fetchKomariNodes}><RefreshCw size={15} />拉取 Komari 节点</button>
                  <button
                    className="button button--secondary"
                    disabled={busy}
                    onClick={() => void runAction(async () => {
                      await api('/api/v1/pilot/komari/sync', { method: 'POST' })
                      notify('已同步全部绑定节点', 'success')
                      await loadAll()
                    })}
                  >
                    立即校准
                  </button>
                </div>
              </div>

              <div className="glass-card" style={{ padding: 20 }}>
                <h3 style={{ margin: '0 0 16px' }}>添加节点绑定</h3>
                <div className="form-grid">
                  <div className="field">
                    <label>阿里云 CDT 账号</label>
                    <select style={selectStyle} value={bindingDraft.account_id} onChange={(e) => setBindingDraft({ ...bindingDraft, account_id: Number(e.target.value) })}>
                      <option value={0}>请选择账号</option>
                      {accounts.map((a) => <option key={a.id} value={a.id}>{accountLabel(a.id)}</option>)}
                    </select>
                  </div>
                  <div className="field">
                    <label>Komari 节点 UUID</label>
                    {komariNodes.length > 0 ? (
                      <select style={selectStyle} value={bindingDraft.node_uuid} onChange={(e) => setBindingDraft({ ...bindingDraft, node_uuid: e.target.value })}>
                        <option value="">请选择节点</option>
                        {komariNodes.map((n) => <option key={n.uuid} value={n.uuid}>{n.name} ({n.uuid.slice(0, 8)})</option>)}
                      </select>
                    ) : (
                      <input style={selectStyle} value={bindingDraft.node_uuid} onChange={(e) => setBindingDraft({ ...bindingDraft, node_uuid: e.target.value })} placeholder="先点上方拉取节点，或手动填 UUID" />
                    )}
                  </div>
                </div>
                <div style={{ marginTop: 18, display: 'flex', gap: 18, alignItems: 'center', flexWrap: 'wrap' }}>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={bindingDraft.sync_limit} onChange={(e) => setBindingDraft({ ...bindingDraft, sync_limit: e.target.checked })} />
                    同时同步月流量上限（如 200GB / 出站）
                  </label>
                  <button className="button button--primary" disabled={busy} onClick={saveBinding}><Plus size={15} />绑定节点</button>
                </div>
              </div>

              {bindings.map((b) => (
                <div key={b.account_id} className="glass-card" style={{ padding: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
                  <div>
                    <strong>{accountLabel(b.account_id)}</strong> ⇄ <code>{b.node_name || b.node_uuid}</code>
                    <div className="muted" style={{ fontSize: 12 }}>
                      上次校准：{(b.last_synced_gb ?? 0).toFixed(2)} GB {b.last_error ? `· 错误: ${b.last_error}` : ''}
                    </div>
                  </div>
                  <button
                    className="button button--secondary"
                    disabled={busy}
                    onClick={() => void runAction(async () => {
                      await api(`/api/v1/pilot/komari/bindings/${b.account_id}`, { method: 'DELETE' })
                      notify('已解绑 Komari 节点', 'success')
                      await loadAll()
                    })}
                  >
                    <Trash2 size={14} />
                  </button>
                </div>
              ))}
            </div>
          )}
        </div>
      </section>
    </div>
  )
}
