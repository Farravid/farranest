This release adds the ability to manage avatars of your contacts using the Files feature.

### Upgrade notes

⚠️ Please make sure you backup your database before upgrading.

This version requires to run migrations (`php artisan migrate`).

⚠️ There is also one potential breaking change: we now require PHP 7.3.

⚠️ We also made a change on how we store and manage avatars. You need to run a one-time command to move any previous avatars to a new directory.

Run this command only once: `php artisan monica:moveavatarstophotosdirectory`.

Or if you are running Monica in a docker container:

`docker exec -it monicahq_monicahq_1 php artisan monica:moveavatarstophotosdirectory`

(replace `monicahq_monicahq_1` with the name of your container found with docker ps)

🌍 much to our contributors and translators for their work.

#### ✳️ Added

* Update vagrant box create ([#2697](https://github.com/monicahq/monica/pull/2697).
* Use pretty-radio and optimize vue.js components ([#2750](https://github.com/monicahq/monica/pull/2750).
* Add stepparent/stepchild as a relationship ([#2723](https://github.com/monicahq/monica/pull/2723).
* Hide stay-in-touch for deceased contacts ([#2845](https://github.com/monicahq/monica/pull/2845).
* Clean DAV sync tokens ([#2813](https://github.com/monicahq/monica/pull/2813).
* Add stripe webhook handle ([#2890](https://github.com/monicahq/monica/pull/2890).
* Add notion of _me_ as a contact ([#2899](https://github.com/monicahq/monica/pull/2899).
* Change avatar management ([#2112](https://github.com/monicahq/monica/pull/2112).
* Vcard photo import ([#2915](https://github.com/monicahq/monica/pull/2915).
* Add journal entry edit option ([#2802](https://github.com/monicahq/monica/pull/2802).
* Paginate the Contacts page and improve database performance ([#2135](https://github.com/monicahq/monica/pull/2135).
* Create passport keys for OAuth access on docker image ([#2946](https://github.com/monicahq/monica/pull/2946).
* Better age display ([#2958](https://github.com/monicahq/monica/pull/2958).

#### ✴️ Changed

* Fix passport personal access token client creation ([#2718](https://github.com/monicahq/monica/pull/2718).
* Fix composer scripts ([#2721](https://github.com/monicahq/monica/pull/2721).
* Reduce js files size ([#2735](https://github.com/monicahq/monica/pull/2735).
* Set up CI with Azure Pipelines ([#2767](https://github.com/monicahq/monica/pull/2767).
* Activate browser tests ([#2769](https://github.com/monicahq/monica/pull/2769).
* Activate azure deploy ([#2772](https://github.com/monicahq/monica/pull/2772).
* Fix azure deploy ([#2773](https://github.com/monicahq/monica/pull/2773).
* Remove ssh task ([#2775](https://github.com/monicahq/monica/pull/2775).
* Optimize dockerfile ([#2739](https://github.com/monicahq/monica/pull/2739).
* Fix dockerfile ([#2776](https://github.com/monicahq/monica/pull/2776).
* Fix ci run for forked repos ([#2777](https://github.com/monicahq/monica/pull/2777).
* Fix rebase command ([#2779](https://github.com/monicahq/monica/pull/2779).
* Fix setting commit number ([#2780](https://github.com/monicahq/monica/pull/2780).
* Add more detailed MailGun instructions ([#2757](https://github.com/monicahq/monica/pull/2757).
* Fix Dockerfile.dev file ([#2785](https://github.com/monicahq/monica/pull/2785).
* Simplify docker installation process ([#2817](https://github.com/monicahq/monica/pull/2817).
* Update eslint to version 6.0.1 ([#2798](https://github.com/monicahq/monica/pull/2798).
* Improve changelog ([#2869](https://github.com/monicahq/monica/pull/2869).
* Remove xdebug ([#2873](https://github.com/monicahq/monica/pull/2873).
* Add Ubuntu version number ([#2839](https://github.com/monicahq/monica/pull/2839).
* Deps): update monicahq/laravel-sabre to version 1.1 ([#2868](https://github.com/monicahq/monica/pull/2868).
* Remove useless mutators ([#2888](https://github.com/monicahq/monica/pull/2888).
* Add support button ([#2898](https://github.com/monicahq/monica/pull/2898).
* Add getFullDate function ([#2907](https://github.com/monicahq/monica/pull/2907).
* Fix greenkeeper build ([#2929](https://github.com/monicahq/monica/pull/2929).
* Update i18n ([#2933](https://github.com/monicahq/monica/pull/2933).
* Set l10n crowdin build skip ([#2935](https://github.com/monicahq/monica/pull/2935).
* Set l10n crowdin build skip (with quotes) ([#2936](https://github.com/monicahq/monica/pull/2936).
* Reduce number of queries ([#2938](https://github.com/monicahq/monica/pull/2938).
* Enhance contacts display and search ([#2959](https://github.com/monicahq/monica/pull/2959).
* Fix sonar errors ([#2966](https://github.com/monicahq/monica/pull/2966).
* Add instructions for configuring ses to send mail. ([#2939](https://github.com/monicahq/monica/pull/2939).
* OAuth proxy through HTTP kernel ([#2969](https://github.com/monicahq/monica/pull/2969).

#### ⚛ Fixed

* Fix date selection with locale ([#2700](https://github.com/monicahq/monica/pull/2700).
* Fix missing datepicker css ([#2701](https://github.com/monicahq/monica/pull/2701).
* Fix stripe payment UI ([#2702](https://github.com/monicahq/monica/pull/2702).
* Fix some UX errors ([#2703](https://github.com/monicahq/monica/pull/2703).
* Fix relationship id with no gender ([#2705](https://github.com/monicahq/monica/pull/2705).
* Fix relationship list view ([#2710](https://github.com/monicahq/monica/pull/2710).
* Fix touch updated_at on stay in touch trigger job ([#2722](https://github.com/monicahq/monica/pull/2722).
* Correct link for deceased flag in archived contacts list ([#2834](https://github.com/monicahq/monica/pull/2834).
* Fix vcard export with empty gender ([#2880](https://github.com/monicahq/monica/pull/2880).
* Fix exception in case a user register twice ([#2882](https://github.com/monicahq/monica/pull/2882).
* Fix last consulted list ([#2887](https://github.com/monicahq/monica/pull/2887).
* Rename preferences typo ([#2684](https://github.com/monicahq/monica/pull/2684).
* Fix subscription cancel ([#2886](https://github.com/monicahq/monica/pull/2886).
* Fix conversation list show ([#2892](https://github.com/monicahq/monica/pull/2892).
* Fix phone call update ([#2893](https://github.com/monicahq/monica/pull/2893).
* Fix conversation creation ([#2894](https://github.com/monicahq/monica/pull/2894).
* Fix the display message ([#2911](https://github.com/monicahq/monica/pull/2911).
* Fix same contact selection in multi-search ([#2912](https://github.com/monicahq/monica/pull/2912).
* Fix avatar browser reload ([#2914](https://github.com/monicahq/monica/pull/2914).
* Fix url for subdir installations ([#2949](https://github.com/monicahq/monica/pull/2949).
* Fix partial/real contact edit on relationship ([#2961](https://github.com/monicahq/monica/pull/2961).
* Fix migration and contact delete in case a DB prefix is used ([#2960](https://github.com/monicahq/monica/pull/2960).
* Fix getting infos about country without providing ip ([#2965](https://github.com/monicahq/monica/pull/2965).
