import { Component } from '@angular/core';
import { RouterLink } from '@angular/router';

/** Shared page header; trailing content projects into the header row for reuse across screens. */
@Component({
  selector: 'app-header',
  imports: [RouterLink],
  templateUrl: './header.html',
})
export class AppHeader {}
