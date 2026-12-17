import { AfterViewInit, Component, ElementRef, inject, viewChild } from '@angular/core';
import { RouterLink } from '@angular/router';

@Component({
  selector: 'app-document-details-placeholder',
  imports: [RouterLink],
  templateUrl: './document-details-placeholder.html',
})
export class DocumentDetailsPlaceholder implements AfterViewInit {
  private readonly heading = viewChild<ElementRef<HTMLElement>>('detailsHeading');

  ngAfterViewInit(): void {
    this.heading()?.nativeElement.focus();
  }
}
