import { useNavigate } from 'react-router';
import { ExternalLink } from 'lucide-react';
import { clearToken, isAuthenticated } from '@/lib/auth';

export default function TopBar() {
  const navigate = useNavigate();
  const authed = isAuthenticated();

  const handleLogout = () => {
    clearToken();
    navigate('/login');
  };

  return (
    <header className="flex h-12 items-center justify-between border-b bg-white px-6">
      <div />
      <div className="flex items-center gap-4 text-sm">
        <a
          href="/api/docs"
          target="_blank"
          rel="noopener noreferrer"
          className="flex items-center gap-1 text-slate-500 hover:text-slate-900"
        >
          文档
          <ExternalLink className="h-3 w-3" />
        </a>
        {authed && (
          <button
            onClick={handleLogout}
            className="text-slate-500 hover:text-slate-900"
          >
            退出
          </button>
        )}
      </div>
    </header>
  );
}
