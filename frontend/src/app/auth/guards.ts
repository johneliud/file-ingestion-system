import { inject } from '@angular/core';
import { CanActivateFn, Router } from '@angular/router';
import { map } from 'rxjs';

import { AuthService } from './auth.service';

/** UX-only guard: backend requireAuth middleware enforces; this picks the screen. */
export const authGuard: CanActivateFn = (_route, state) => {
  const auth = inject(AuthService);
  const router = inject(Router);
  return auth
    .revalidate()
    .pipe(
      map((identity) =>
        identity === null
          ? router.createUrlTree(['/login'], { queryParams: { returnUrl: state.url } })
          : true,
      ),
    );
};

/** Keeps signed-in visitors out of the sign-in and registration screens. */
export const guestGuard: CanActivateFn = () => {
  const auth = inject(AuthService);
  const router = inject(Router);
  return auth
    .revalidate()
    .pipe(map((identity) => (identity === null ? true : router.createUrlTree(['/dashboard']))));
};
