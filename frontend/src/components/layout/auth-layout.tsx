import { Outlet, redirect } from 'react-router';
import { isAuthenticated } from '@/lib/auth';
import Sidebar from '@/components/layout/sidebar';

export function authLoader() {
  if (!isAuthenticated()) return redirect('/login');
  return null;
}

export function loginLoader() {
  if (isAuthenticated()) return redirect('/tenants');
  return null;
}

export default function AuthLayout() {
  return (
    <div className="flex flex-1">
      <Sidebar />
      <main className="flex-1 overflow-auto bg-slate-50 p-6">
        <Outlet />
      </main>
    </div>
  );
}
