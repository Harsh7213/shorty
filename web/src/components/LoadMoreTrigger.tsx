import { useEffect, useRef } from 'react';
import { Box, CircularProgress } from '@mui/material';

export default function LoadMoreTrigger({
  hasMore,
  loading,
  onLoadMore
}: {
  hasMore: boolean;
  loading: boolean;
  onLoadMore: () => void;
}) {
  const triggerRef = useRef<HTMLDivElement>(null);

  useEffect(() => {
    const trigger = triggerRef.current;
    if (!trigger || !hasMore || loading) return;

    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting) onLoadMore();
      },
      { rootMargin: '300px' }
    );
    observer.observe(trigger);
    return () => observer.disconnect();
  }, [hasMore, loading, onLoadMore]);

  if (!hasMore && !loading) return null;

  return (
    <Box
      ref={triggerRef}
      role={loading ? 'status' : undefined}
      aria-label={loading ? 'Loading more links' : undefined}
      sx={{ display: 'flex', justifyContent: 'center', minHeight: 8, py: 1 }}
    >
      {loading && <CircularProgress size={20} />}
    </Box>
  );
}
