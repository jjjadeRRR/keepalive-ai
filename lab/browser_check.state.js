async (page) => {
  return page.evaluate(async () => {
    const response = await fetch('/api/keepalive/status', { headers: {
      Authorization: 'Bearer ' + localStorage.getItem('aiops_auth_token'),
    } });
    const status = await response.json();
    const task = status.tasks.find((candidate) => candidate.id === 1);
    return { mode: status.mode, savedInterval: status.config.interval_seconds,
      taskOne: task ? { id: task.id, status: task.status, attempts: task.attempts } : null };
  });
}
