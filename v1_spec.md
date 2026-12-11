# NBA Caller Application 

Your task is to build the simplest possible Mobile Compatible stack to support the following proposed applicaiton. 

At every part of this system we should aim to be as simple, and robust as possible, no un needed parts or over complications. This is a prototype. 

This application is to be used by an indiviual at a basketball game to relay live game infromation as fast as possible back to us. 

This application will serve two interfaces: 

1. The user/input interface. 
2. The "trader side" interface that will show the game state based on the user's inputs across the game state variables that we track, showing time stamps as to when the trader side got the update. 


## Requirements: 

1. Mobile accessible, added web application. Ie can add it as an icon to the home screen. 
2. Optimized for speed at every point possible. 
3. Two large team buttons, click for who has posession, highlight which one the user has selected. 
4. ball in play toggle button. 
5. shooting, and defensive foul buttons 
6. 2PT, and 3PT made buttons 
7. Sub menu for the free throw case, miss/made buttons for selection 
8. Undo button that reverses the last action. 
9. Minimize the volume of data sending. 
10. Minimize latency. 
11. Minimize the possiblity for user miss-use/miss-clicks. 
12. Clear indications of what the last click was with some sort of flash on user screen. 
13. Save, and be able to download, logs of all user inputs. 


# Authentication: 

For authenticaiton we will use simple http authentication methods. 


# Design 

Please see this image as a guide for development; /Users/jameshutchins/nba_application/signal-2026-12-08-11-26-14-794.jpg

