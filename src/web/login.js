'use strict';
document.addEventListener('DOMContentLoaded', () => {
  Sprite.mount();
  document.getElementById('login-desk').innerHTML = Desk.html({ id: 'login', status: 'waiting', agents: { running: [] } }, 'fill');
  const form = document.getElementById('login-form');
  const err = document.getElementById('error');
  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    err.textContent = '';
    const token = document.getElementById('token').value;
    try {
      const res = await fetch('/api/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ token }) });
      if (res.ok) {
        await res.json().catch(() => null);
        window.location.href = '/';
      } else if (res.status === 429) err.textContent = 'Too many attempts. Try again later.';
      else err.textContent = 'Access denied';
    } catch (_) {
      err.textContent = 'Connection error';
    }
  });
});
