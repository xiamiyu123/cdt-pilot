import { useCallback, useEffect, useState } from 'react'
import type { CSSProperties } from 'react'
import { Globe2, Layers, Link2, Play, Plus, RefreshCw, Save, Trash2, X } from 'lucide-react'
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

export default function PilotModal({
  accounts,
  onClose,
  notify,
}: {
  accounts: Account[]
  onClose: () => void
  notify: (message: string, tone?: ToastTone) => void
}) {
  const [tab, setTab] = useState<'pools' | 'ddns' | 'komari'>('pools')
  const [pools, setPools] = useState<Pool[]>([])
  const [ddnsList, setDdnsList] = useState<DDNSRecord[]>([])
  const [komariCfg, setKomariCfg] = useState<KomariConfig>({ enabled: false, base_url: 'http://127.0.0.1:25774' })
  const [komariNodes, setKomariNodes] = useState<KomariNode[]>([])
  const [bindings, setBindings] = useState<KomariBinding[]>([])
  const [busy, setBusy] = useState(false)

  const [poolDraft, setPoolDraft] = useState<Pool>({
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

  const [ddnsDraft, setDdnsDraft] = useState<DDNSRecord>({
    id: 0,
    name: '',
    zone_id: '',
    api_token: '',
    record_type: 'A',
    proxied: false,
    ttl: 60,
    probe_port: 0,
    target_type: 'pool',
    target_id: 0,
    enabled: true,
  })

  const [bindingDraft, setBindingDraft] = useState<KomariBinding>({
    account_id: accounts[0]?.id ?? 0,
    node_uuid: '',
    node_name: '',
    sync_limit: true,
    enabled: true,
  })

  const loadAll = useCallback(async () => {
    try {
      const [pRes, dRes, kCfg, bRes] = await Promise.all([
        api<{ pools: Pool[] }>('/api/v1/pilot/pools'),
        api<{ records: DDNSRecord[] }>('/api/v1/pilot/ddns'),
        api<KomariConfig>('/api/v1/pilot/komari/config'),
        api<{ bindings: KomariBinding[] }>('/api/v1/pilot/komari/bindings'),
      ])
      setPools(pRes.pools ?? [])
      setDdnsList(dRes.records ?? [])
      setKomariCfg(kCfg)
      setBindings(bRes.bindings ?? [])
    } catch (err) {
      notify(err instanceof Error ? err.message : '加载 Pilot 配置失败', 'error')
    }
  }, [notify])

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
      if (exists) {
        return { ...prev, members: prev.members.filter((m) => m.account_id !== accountId) }
      }
      return {
        ...prev,
        members: [...prev.members, { account_id: accountId, position: prev.members.length, shift_value: 12 }],
      }
    })
  }

  const savePool = async () => {
    if (!poolDraft.name.trim()) return notify('请填写流量池名称', 'error')
    if (poolDraft.members.length === 0) return notify('请至少选择一个成员账号', 'error')
    setBusy(true)
    try {
      const endpoint = poolDraft.id > 0 ? `/api/v1/pilot/pools/${poolDraft.id}` : '/api/v1/pilot/pools'
      await api(endpoint, { method: poolDraft.id > 0 ? 'PUT' : 'POST', body: JSON.stringify(poolDraft) })
      notify('流量池已保存', 'success')
      setPoolDraft({ ...poolDraft, id: 0, name: '', members: [] })
      await loadAll()
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存失败', 'error')
    } finally {
      setBusy(false)
    }
  }

  const saveDDNS = async () => {
    if (!ddnsDraft.name.trim() || !ddnsDraft.zone_id.trim()) return notify('请填写域名和 Zone ID', 'error')
    setBusy(true)
    try {
      const endpoint = ddnsDraft.id > 0 ? `/api/v1/pilot/ddns/${ddnsDraft.id}` : '/api/v1/pilot/ddns'
      await api(endpoint, { method: ddnsDraft.id > 0 ? 'PUT' : 'POST', body: JSON.stringify(ddnsDraft) })
      notify('DDNS 记录已保存', 'success')
      setDdnsDraft({ ...ddnsDraft, id: 0, name: '', api_token: '' })
      await loadAll()
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存 DDNS 失败', 'error')
    } finally {
      setBusy(false)
    }
  }

  const saveKomari = async () => {
    setBusy(true)
    try {
      await api('/api/v1/pilot/komari/config', { method: 'PUT', body: JSON.stringify(komariCfg) })
      notify('Komari 连接配置已保存', 'success')
      await loadAll()
    } catch (err) {
      notify(err instanceof Error ? err.message : '保存失败', 'error')
    } finally {
      setBusy(false)
    }
  }

  const fetchKomariNodes = async () => {
    setBusy(true)
    try {
      const res = await api<{ nodes: KomariNode[] }>('/api/v1/pilot/komari/nodes')
      setKomariNodes(res.nodes ?? [])
      notify(`已获取 ${res.nodes?.length ?? 0} 个 Komari 节点`, 'success')
    } catch (err) {
      notify(err instanceof Error ? err.message : '拉取节点失败，请先保存 Komari 地址与 API Key', 'error')
    } finally {
      setBusy(false)
    }
  }

  const saveBinding = async () => {
    if (!bindingDraft.account_id || !bindingDraft.node_uuid.trim()) return notify('请选择账号和 Komari 节点 UUID', 'error')
    setBusy(true)
    try {
      const matched = komariNodes.find((n) => n.uuid === bindingDraft.node_uuid)
      await api('/api/v1/pilot/komari/bindings', {
        method: 'POST',
        body: JSON.stringify({ ...bindingDraft, node_name: matched?.name || bindingDraft.node_name }),
      })
      notify('Komari 节点绑定已保存', 'success')
      await loadAll()
    } catch (err) {
      notify(err instanceof Error ? err.message : '绑定失败', 'error')
    } finally {
      setBusy(false)
    }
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
          <button className={tab === 'pools' ? 'active' : ''} onClick={() => setTab('pools')}>
            <Layers size={16} />流量池轮替 ({pools.length})
          </button>
          <button className={tab === 'ddns' ? 'active' : ''} onClick={() => setTab('ddns')}>
            <Globe2 size={16} />Cloudflare DDNS ({ddnsList.length})
          </button>
          <button className={tab === 'komari' ? 'active' : ''} onClick={() => setTab('komari')}>
            <Link2 size={16} />Komari 节点校准 ({bindings.length})
          </button>
        </nav>

        <div className="settings-content">
          {tab === 'pools' && (
            <div style={{ display: 'grid', gap: 18 }}>
              <div className="glass-card" style={{ padding: 20 }}>
                <h3 style={{ margin: '0 0 16px' }}>{poolDraft.id ? `编辑流量池 #${poolDraft.id}` : '新建流量池'}</h3>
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
                  <div className="muted" style={{ fontSize: 12, marginBottom: 8 }}>选择池成员（按选择顺序排列）：</div>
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

                <div style={{ marginTop: 18, display: 'flex', gap: 18, alignItems: 'center', flexWrap: 'wrap' }}>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={poolDraft.stop_standby} onChange={(e) => setPoolDraft({ ...poolDraft, stop_standby: e.target.checked })} />
                    切流后自动停机待机成员
                  </label>
                  <label style={{ display: 'flex', alignItems: 'center', gap: 6, fontSize: 13 }}>
                    <input type="checkbox" checked={poolDraft.enabled} onChange={(e) => setPoolDraft({ ...poolDraft, enabled: e.target.checked })} />
                    启用池调度
                  </label>
                  <button className="button button--primary" disabled={busy} onClick={() => void savePool()}>
                    <Plus size={15} />保存流量池
                  </button>
                </div>
              </div>

              {pools.map((p) => (
                <div key={p.id} className="glass-card" style={{ padding: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                  <div>
                    <strong>{p.name}</strong> · <span className="muted">{p.mode}</span> · 当班：{p.active_account_id ? accountLabel(p.active_account_id) : '未指定'}
                    {p.global_fused && <span style={{ color: '#ef4444', marginLeft: 8 }}>[全局熔断]</span>}
                    <div className="muted" style={{ fontSize: 12, marginTop: 4 }}>
                      成员：{p.members.map((m) => accountLabel(m.account_id)).join(' → ')}
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button className="button button--secondary" onClick={() => void api(`/api/v1/pilot/pools/${p.id}/evaluate`, { method: 'POST' }).then(() => { notify('已触发池评估', 'success'); return loadAll() }).catch((e) => notify(e.message, 'error'))}>
                      <Play size={14} />立即评估
                    </button>
                    <button className="button button--secondary" onClick={() => setPoolDraft(p)}>编辑</button>
                    <button className="button button--secondary" onClick={() => void api(`/api/v1/pilot/pools/${p.id}`, { method: 'DELETE' }).then(loadAll)}>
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
                <h3 style={{ margin: '0 0 16px' }}>{ddnsDraft.id ? `编辑 DDNS #${ddnsDraft.id}` : '添加 Cloudflare DDNS 记录'}</h3>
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
                    <label>Cloudflare API Token（留空保持原值）</label>
                    <input style={selectStyle} type="password" value={ddnsDraft.api_token || ''} onChange={(e) => setDdnsDraft({ ...ddnsDraft, api_token: e.target.value })} placeholder={ddnsDraft.token_configured ? '已加密保存' : '填入 DNS Edit Token'} />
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
                  <button className="button button--primary" disabled={busy} onClick={() => void saveDDNS()}>
                    <Save size={15} />保存记录
                  </button>
                </div>
              </div>

              {ddnsList.map((r) => (
                <div key={r.id} className="glass-card" style={{ padding: 16, display: 'flex', justifyContent: 'space-between', alignItems: 'center', gap: 12, flexWrap: 'wrap' }}>
                  <div>
                    <strong>{r.name}</strong> ({r.record_type}) → <code>{r.last_ip || '未同步'}</code>
                    <div className="muted" style={{ fontSize: 12 }}>
                      目标：{r.target_type} #{r.target_id} · TTL {r.ttl}s {r.last_error ? `· 错误: ${r.last_error}` : ''}
                    </div>
                  </div>
                  <div style={{ display: 'flex', gap: 8 }}>
                    <button className="button button--secondary" onClick={() => void api(`/api/v1/pilot/ddns/${r.id}/sync`, { method: 'POST' }).then(() => { notify('DDNS 已同步', 'success'); return loadAll() }).catch((e) => notify(e.message, 'error'))}>
                      <RefreshCw size={14} />立即同步
                    </button>
                    <button className="button button--secondary" onClick={() => setDdnsDraft({ ...r, api_token: '' })}>编辑</button>
                    <button className="button button--secondary" onClick={() => void api(`/api/v1/pilot/ddns/${r.id}`, { method: 'DELETE' }).then(loadAll)}>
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
                  <button className="button button--primary" disabled={busy} onClick={() => void saveKomari()}><Save size={15} />保存连接</button>
                  <button className="button button--secondary" disabled={busy} onClick={() => void fetchKomariNodes()}><RefreshCw size={15} />拉取 Komari 节点</button>
                  <button className="button button--secondary" disabled={busy} onClick={() => void api('/api/v1/pilot/komari/sync', { method: 'POST' }).then(() => { notify('已同步全部绑定节点', 'success'); return loadAll() }).catch((e) => notify(e.message, 'error'))}>立即校准</button>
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
                  <button className="button button--primary" disabled={busy} onClick={() => void saveBinding()}><Plus size={15} />绑定节点</button>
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
                  <button className="button button--secondary" onClick={() => void api(`/api/v1/pilot/komari/bindings/${b.account_id}`, { method: 'DELETE' }).then(loadAll)}>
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
