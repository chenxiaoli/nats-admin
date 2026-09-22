import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { client } from './client';

export interface ServerStats {
  name: string;
  id: string;
  connections: number;
  subscriptions: number;
  in_msgs: number;
  out_msgs: number;
  in_bytes: number;
  out_bytes: number;
  uptime: string;
}

export interface AccountStats {
  account_id: string;
  connections: number;
  total_conns: number;
}

export const useServerStats = () =>
  useQuery({
    queryKey: ['monitor', 'servers'],
    queryFn: async () => {
      const r = await client.get('/monitor/server');
      return (r.data as { servers: ServerStats[] }).servers ?? [];
    },
    refetchInterval: 10000,
  });

export const useAccountStats = () =>
  useQuery({
    queryKey: ['monitor', 'accounts'],
    queryFn: async () => {
      const r = await client.get('/monitor/tenants');
      return (r.data as { accounts: AccountStats[] }).accounts ?? [];
    },
    refetchInterval: 10000,
  });

export function useMonitorWS() {
  const [data, setData] = useState<{ servers: ServerStats[]; accounts: AccountStats[] } | null>(null);
  useEffect(() => {
    const proto = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    const ws = new WebSocket(`${proto}//${window.location.host}/api/v1/ws/monitor`);
    ws.onmessage = (e) => setData(JSON.parse(e.data));
    ws.onerror = () => ws.close();
    return () => ws.close();
  }, []);
  return data;
}

export interface ResolverSysConn {
  up: boolean;
  last_error?: string;
  since: string;
  last_reconcile_at?: string;
}

export interface UnsyncedTenant {
  tenant_id: string;
  name: string;
  account_public_key: string;
  resolver_error?: string;
  updated_at: string;
}

export interface ResolverHealth {
  sys_conn: ResolverSysConn;
  last_reconcile_at?: string;
  unsynced_count: number;
  unsynced: UnsyncedTenant[] | null;
}

export const useResolverHealth = () =>
  useQuery({
    queryKey: ['monitor', 'resolver'],
    queryFn: async () => (await client.get<ResolverHealth>('/monitor/resolver')).data,
    refetchInterval: 30000,
  });

export const useReconcile = () => {
  const qc = useQueryClient();
  return useMutation({
    mutationFn: async () =>
      (await client.post<{ pushed: number; failed: number }>('/admin/reconcile')).data,
    onSuccess: () => {
      qc.invalidateQueries({ queryKey: ['tenants'] });
      qc.invalidateQueries({ queryKey: ['monitor', 'resolver'] });
    },
  });
};
