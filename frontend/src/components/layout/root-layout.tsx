import { Outlet } from 'react-router';
import TopBar from '@/components/layout/topbar';

export default function RootLayout() {
  return (
    <div className="flex h-screen flex-col">
      <TopBar />
      <div className="flex flex-1 overflow-hidden">
        <Outlet />
      </div>
    </div>
  );
}