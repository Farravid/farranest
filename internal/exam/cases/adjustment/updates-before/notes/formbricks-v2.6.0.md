Formbricks v2.6 introduces advanced logic jumps for surveys, allowing you to add more advanced branching logic to your surveys including variables, and/or conditions and many more. This release also includes a lot of bug fixes, big performance improvements to website and app surveys and a lot of stability improvements 🚀


---

> [!IMPORTANT]    
> **Server-side action deprecation ⚠️** This release includes the last step of the server-side action tracking deprecation (previously used for segment filtering by performed actions). The migrations included in this release will delete all tracked actions from the database. If you still need these action records, please make sure to export them before upgrading.

> [!IMPORTANT]    
> **Data migration required ⚠️** This release includes a data migration to handle skipped CTA responses. Please follow the [instructions on the Migration page](https://formbricks.com/docs/self-hosting/migration-guide) in the docs to learn how to run the data migration needed.

## What's Changed
* feat: Advanced logic editor in https://github.com/formbricks/formbricks/pull/3020
* feat: Add last used indicator on login page in https://github.com/formbricks/formbricks/pull/3376
* feat: Data table for persons in https://github.com/formbricks/formbricks/pull/3154
* feat: Introduce Formbricks CX in https://github.com/formbricks/formbricks/pull/3152
* feat: Make app surveys scalable in https://github.com/formbricks/formbricks/pull/3024
* feat: Randomize row order matrix questions in https://github.com/formbricks/formbricks/pull/3233
* feat: Search bar in persons table in https://github.com/formbricks/formbricks/pull/3169
* feat: adds auto animate to survey questions in https://github.com/formbricks/formbricks/pull/3147
* feat: adds contact info question type in https://github.com/formbricks/formbricks/pull/3176
* feat: custom data fetching for surveys table in https://github.com/formbricks/formbricks/pull/3318
* feat: info about new formbricks version in https://github.com/formbricks/formbricks/pull/3126
* feat: product configuration pages loading skeletons in https://github.com/formbricks/formbricks/pull/3262
* feat: update CSAT template #3212 in https://github.com/formbricks/formbricks/pull/3242
* docs: add shareable dashboard page in https://github.com/formbricks/formbricks/pull/3188
* docs: update page.mdx in https://github.com/formbricks/formbricks/pull/3265
* fix: S3 endpoint was wrong in docs in https://github.com/formbricks/formbricks/pull/3182
* fix: 50% scroll in https://github.com/formbricks/formbricks/pull/3174
* fix: Add reference to the API in the Single Use Link docs #3257 in https://github.com/formbricks/formbricks/pull/3280
* fix: Added DialogTitle and DialogDescription components to the dialog. in https://github.com/formbricks/formbricks/pull/3146
* fix: Align the UI for the different survey states in https://github.com/formbricks/formbricks/pull/3225
* fix: Debug Mode Link in Website & App Connection page is broken #3544 in https://github.com/formbricks/formbricks/pull/3616
* fix: Each child in a list should have a unique "key" prop in https://github.com/formbricks/formbricks/pull/3533
* fix: Error when setting up project in GitHub Codespaces in https://github.com/formbricks/formbricks/pull/3483
* fix: Fixes issue where attempting to signin with google OAuth throws a "user exists" error instead of logging in in https://github.com/formbricks/formbricks/pull/3355
* fix: Incorrect Error Toast for Ending Card in https://github.com/formbricks/formbricks/pull/3306
* fix: Make js assets cachable in https://github.com/formbricks/formbricks/pull/3337
* fix: Moved Integrations in Formbricks Docs to Core Features in https://github.com/formbricks/formbricks/pull/3551
* fix: Oveview Page Redirect and Contributing Section Redirects Links… in https://github.com/formbricks/formbricks/pull/3365
* fix: Update docs link to point to the quickstart (3539) in https://github.com/formbricks/formbricks/pull/3548
* fix: Validate button link input to only accept URLs #3258 in https://github.com/formbricks/formbricks/pull/3268
* fix: add discord icon in organisation tab sub menu in https://github.com/formbricks/formbricks/pull/3349
* fix: added brand color to loader #3205 in https://github.com/formbricks/formbricks/pull/3237
* fix: added logging in actionClient in https://github.com/formbricks/formbricks/pull/3695
* fix: adding packages for vite plugins in https://github.com/formbricks/formbricks/pull/3688
* fix: api errors in https://github.com/formbricks/formbricks/pull/3150
* fix: attribute activity not loading in https://github.com/formbricks/formbricks/pull/3721
* fix: autofocus and keyboard navigation issues in https://github.com/formbricks/formbricks/pull/3328
* fix: billing tab in https://github.com/formbricks/formbricks/pull/3138
* fix: broken redirect links in `developer-docs/contributing` in https://github.com/formbricks/formbricks/pull/3343
* fix: chromatic github action in https://github.com/formbricks/formbricks/pull/3357
* fix: dark mode in demo apps #3209 in https://github.com/formbricks/formbricks/pull/3241
* fix: docs navigation dropdowns with the same title in https://github.com/formbricks/formbricks/pull/3488
* fix: fixed the gap issue in 2nd onboarding screen ui in https://github.com/formbricks/formbricks/pull/3300
* fix: getMonthlyOrganizationResponseCount for free plan users in https://github.com/formbricks/formbricks/pull/3219
* fix: gitpod build error in https://github.com/formbricks/formbricks/pull/3271
* fix: height & width of survey preview when loading in https://github.com/formbricks/formbricks/pull/3234
* fix: improved person fetching in https://github.com/formbricks/formbricks/pull/3161
* fix: issue of triggering opening and closing question paper on clicking on submenu options in https://github.com/formbricks/formbricks/pull/3506
* fix: keyboard opening unexpectedly in https://github.com/formbricks/formbricks/pull/3278
* fix: load more button applies filter in https://github.com/formbricks/formbricks/pull/3167
* fix: load the script via src vs inline in https://github.com/formbricks/formbricks/pull/3330
* fix: matrix survey sync issue in https://github.com/formbricks/formbricks/pull/3283
* fix: merges the app and website js sdk into `@formbricks/js` in https://github.com/formbricks/formbricks/pull/3314
* fix: missing footer in https://github.com/formbricks/formbricks/pull/3253
* fix: mls missing language toggle in https://github.com/formbricks/formbricks/pull/3143
* fix: notes not appearing in https://github.com/formbricks/formbricks/pull/3131
* fix: notification settings not working correctly in https://github.com/formbricks/formbricks/pull/3246
* fix: notion integration in https://github.com/formbricks/formbricks/pull/3162
* fix: person loading skeleton in https://github.com/formbricks/formbricks/pull/3160
* fix: preserve last environment id in https://github.com/formbricks/formbricks/pull/3185
* fix: product headline in https://github.com/formbricks/formbricks/pull/3173
* fix: remove Buffer import from Pixel in https://github.com/formbricks/formbricks/pull/3168
* fix: remove pulp ficiton from onboarding in https://github.com/formbricks/formbricks/pull/3187
* fix: remove scrollbar in rich text editor in https://github.com/formbricks/formbricks/pull/3236
* fix: remove side quests from repo in https://github.com/formbricks/formbricks/pull/3312
* fix: removed the tabs border in https://github.com/formbricks/formbricks/pull/3282
* fix: removes rewrites from next config in https://github.com/formbricks/formbricks/pull/3149
* fix: response delete tooltip cut off in https://github.com/formbricks/formbricks/pull/3289
* fix: rounded corners of NPS in email preview in https://github.com/formbricks/formbricks/pull/3290
* fix: small typos in https://github.com/formbricks/formbricks/pull/3179
* fix: sub-navigation sorting in docs in https://github.com/formbricks/formbricks/pull/3415
* fix: survey preview updation issues in https://github.com/formbricks/formbricks/pull/3269
* fix: template search functionality in https://github.com/formbricks/formbricks/pull/3243
* fix: toast Message while creating the survey in https://github.com/formbricks/formbricks/pull/3240
* fix: too many enterprise license checks on the ee server in https://github.com/formbricks/formbricks/pull/3164
* fix: typo in padding class name in https://github.com/formbricks/formbricks/pull/3346
* fix: unified capitalisation of settings cards in https://github.com/formbricks/formbricks/pull/3340
* fix: update broken links in CONTRIBUTING.md in https://github.com/formbricks/formbricks/pull/3298
* fix: update displays data migration run out of memory on many displays in https://github.com/formbricks/formbricks/pull/3157
* fix: update lower-level license files to match main license in https://github.com/formbricks/formbricks/pull/3247
* fix: username overflow issue in https://github.com/formbricks/formbricks/pull/3501
* fix: validations in integrations in https://github.com/formbricks/formbricks/pull/3238
* fix: whitespace in status text should not break to next line in https://github.com/formbricks/formbricks/pull/3547
* fix: wrong tooltip in survey copy form in https://github.com/formbricks/formbricks/pull/3341
* chore: bump the npm_and_yarn group across 2 directories with 1 update in https://github.com/formbricks/formbricks/pull/3359
* chore: bump the npm_and_yarn group across 2 directories with 1 update in https://github.com/formbricks/formbricks/pull/3449
* chore: Refactor display response relationship in https://github.com/formbricks/formbricks/pull/3100
* chore: add docs build github action in https://github.com/formbricks/formbricks/pull/3358
* chore: add react email dev server & fix package npm deps in https://github.com/formbricks/formbricks/pull/3350
* chore: add turbo to nextjs dev server in https://github.com/formbricks/formbricks/pull/3529
* chore: improve packages endpoint cache to save bandwidth in https://github.com/formbricks/formbricks/pull/3284
* chore: improve pipeline performance in https://github.com/formbricks/formbricks/pull/3184
* chore: move billing page under ee route in https://github.com/formbricks/formbricks/pull/3251
* chore: prepare 2.6 release in https://github.com/formbricks/formbricks/pull/3531
* chore: refactored ranking question in https://github.com/formbricks/formbricks/pull/3313
* chore: removes actions from the backend in https://github.com/formbricks/formbricks/pull/3106
* chore: removes stale action docs in https://github.com/formbricks/formbricks/pull/3166
* chore: update js README for v3 release in https://github.com/formbricks/formbricks/pull/3334
* chore: update prisma version in https://github.com/formbricks/formbricks/pull/3361
* chore: update readme in https://github.com/formbricks/formbricks/pull/3601
* chore: update ui package structure & add shadcn-ui cli support in https://github.com/formbricks/formbricks/pull/3178
* chore: upgrade storybook & docs npm dependencies in https://github.com/formbricks/formbricks/pull/3342
