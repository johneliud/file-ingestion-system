import { inject } from '@angular/core';
import { CanActivateFn, Router } from '@angular/router';
import { map } from 'rxjs';

import { AuthService } from './auth.service';

/**
 * UX-only guard: the backend's requireAuth middleware is the enforcement point, this only decides
 * which screen the visitor sees.
 */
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
