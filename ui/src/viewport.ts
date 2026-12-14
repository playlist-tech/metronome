import { useMediaQuery } from '@mui/material';

export function useNarrow() {
  return useMediaQuery('(max-width: 767px)');
}
